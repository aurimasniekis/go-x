package humakit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// ErrUnregistered is returned, wrapped, by [Operations.Check] when the API
// documents operations that were not registered with [Add].
var ErrUnregistered = errors.New("humakit: operations registered without a rule")

// The operation extensions a [Rule] is written to. They are the ones
// mcpserver.FromOpenAPI reads; humakit does not import that module.
const (
	extMCPClass      = "x-mcp-class"
	extMCPTool       = "x-mcp-tool"
	extMCPPermission = "x-mcp-permission"
)

// markKey is the Operation.Metadata key under which [Add] marks its
// operations. Metadata is not part of the published document.
const markKey = "humakit.operation"

// Authorizer decides whether the caller of a request may use an operation.
// permission is the one of the operation's [Can] rule, or "" for a
// [SignedIn] rule, which only asks for a signed-in caller. ctx is the
// request's context, carrying what the API's authentication middleware put
// there. Any error refuses the request and is answered with [Problem] of it,
// so return apperr errors such as apperr.ErrUnauthenticated or
// apperr.ErrForbidden; other errors are answered with an opaque 500. It is
// called concurrently.
type Authorizer func(ctx context.Context, permission string) error

// Rule says who may call an operation and whether it is an MCP tool. Make one
// with [Can], [SignedIn] or [Public]; [Add] panics on the zero Rule. A Rule
// is an immutable value, safe for concurrent use.
type Rule struct {
	kind       ruleKind
	permission string
	mcp        bool
	mcpClass   string
	mcpTool    string
}

type ruleKind int

const (
	ruleNone ruleKind = iota
	rulePermission
	ruleSignedIn
	rulePublic
)

// Can requires the permission, named by its String method (an rbac.Permission
// for example), which is passed to the [Authorizer]. A nil permission or one
// with an empty name gives the zero Rule, so that it never turns into
// [SignedIn]. The name is published in the OpenAPI document.
func Can(permission fmt.Stringer) Rule {
	if permission == nil {
		return Rule{}
	}
	name := permission.String()
	if name == "" {
		return Rule{}
	}
	return Rule{kind: rulePermission, permission: name}
}

// SignedIn requires a signed-in caller and no particular permission: the
// [Authorizer] is called with "".
func SignedIn() Rule { return Rule{kind: ruleSignedIn} }

// Public lets every caller through; the [Authorizer] is not called.
func Public() Rule { return Rule{kind: rulePublic} }

// MCP returns a copy of the rule that also makes the operation an MCP tool,
// through the x-mcp-class and x-mcp-tool extensions of the OpenAPI document.
// class is "read", "write", "destructive", "sensitive_read" or "excluded";
// [Add] panics on any other. An empty tool means the operation ID.
func (r Rule) MCP(class, tool string) Rule {
	r.mcp, r.mcpClass, r.mcpTool = true, class, tool
	return r
}

// OperationInfo describes one operation registered with [Add].
type OperationInfo struct {
	// ID is the operation ID.
	ID string
	// Method is the HTTP method.
	Method string
	// Path is the path template, including the prefix of a huma.Group.
	Path string
	// Summary is the operation's summary.
	Summary string
	// Permission is the name of the [Can] rule, "" for [SignedIn] and
	// [Public].
	Permission string
	// Public reports a [Public] rule.
	Public bool
	// MCPClass is the class given to [Rule.MCP], "" for other operations.
	MCPClass string
	// MCPTool is the tool name, "" for operations without [Rule.MCP].
	MCPTool string
}

// Operations is a registry of the operations of one API, each with its
// [Rule]. Make one with [NewOperations] and register with [Add] at start-up,
// from one goroutine. After the last Add its methods are safe for concurrent
// use. It must not be copied.
type Operations struct {
	api huma.API
	can Authorizer

	mu   sync.RWMutex
	ids  map[string]bool
	list []OperationInfo
}

// operationMark ties a documented operation to the [Add] call that made it.
type operationMark struct{ owner *Operations }

// NewOperations returns a registry that adds operations to api and asks can
// about their callers. api may be a huma.Group. It returns
// [ErrInvalidOption], wrapped, when api or can is nil.
func NewOperations(api huma.API, can Authorizer) (*Operations, error) {
	if api == nil {
		return nil, fmt.Errorf("%w: api must not be nil", ErrInvalidOption)
	}
	if can == nil {
		return nil, fmt.Errorf("%w: authorizer must not be nil", ErrInvalidOption)
	}
	return &Operations{api: api, can: can, ids: map[string]bool{}}, nil
}

// Add registers op on the API of ops, as huma.Register does, with the rule r.
//
// The rule is enforced by an operation middleware that runs before the
// request's input is read, so a refused caller learns nothing from
// validation. It runs after the API's and group's middlewares, which is where
// authentication belongs (add them before Add), and before the ones in
// op.Middlewares.
//
// The rule is also written to the operation's x-mcp-permission, x-mcp-class
// and x-mcp-tool extensions, replacing any that op already has. They are part
// of the published OpenAPI document, so permission names become public with
// it. Without [Rule.MCP] only x-mcp-permission is written, and only for
// [Can].
//
// Add is for start-up and, like huma.Register, panics on a programmer error:
// a zero Rule, an unknown MCP class, or an empty or duplicate operation ID.
func Add[I, O any](ops *Operations, op huma.Operation, r Rule, h func(context.Context, *I) (*O, error)) {
	mark := ops.prepare(&op, r)
	huma.Register(ops.api, op, h)
	ops.record(mark, &op, r)
}

// prepare checks the rule and the operation ID and adds to op the rule's
// middleware, extensions and mark. It does not modify what op shares with the
// caller.
func (o *Operations) prepare(op *huma.Operation, r Rule) *operationMark {
	// huma does the same replacement when it documents an operation.
	op.OperationID = strings.ReplaceAll(op.OperationID, " ", "-")
	switch {
	case op.OperationID == "":
		panic(fmt.Sprintf("humakit: %s %s has no operation ID", op.Method, op.Path))
	case r.kind == ruleNone:
		panic("humakit: operation " + op.OperationID + " has no rule")
	case r.mcp && !slices.Contains([]string{"read", "write", "destructive", "sensitive_read", "excluded"}, r.mcpClass):
		panic(fmt.Sprintf("humakit: operation %s has unknown MCP class %q", op.OperationID, r.mcpClass))
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ids[op.OperationID] {
		panic("humakit: duplicate operation ID: " + op.OperationID)
	}
	o.ids[op.OperationID] = true

	ext := maps.Clone(op.Extensions)
	if ext == nil {
		ext = map[string]any{}
	}
	delete(ext, extMCPClass)
	delete(ext, extMCPTool)
	delete(ext, extMCPPermission)
	if r.permission != "" {
		ext[extMCPPermission] = r.permission
	}
	if r.mcp {
		ext[extMCPClass] = r.mcpClass
		tool := r.mcpTool
		if tool == "" {
			tool = op.OperationID
		}
		ext[extMCPTool] = tool
	}
	op.Extensions = ext

	mark := &operationMark{owner: o}
	meta := maps.Clone(op.Metadata)
	if meta == nil {
		meta = map[string]any{}
	}
	meta[markKey] = mark
	op.Metadata = meta

	op.Middlewares = append(huma.Middlewares{o.guard(r)}, op.Middlewares...)
	return mark
}

// guard is the middleware that enforces r.
func (o *Operations) guard(r Rule) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if r.kind != rulePublic {
			if err := o.can(ctx.Context(), r.permission); err != nil {
				writeProblem(ctx, Problem(err))
				return
			}
		}
		next(ctx)
	}
}

// record adds what huma documented for mark to the list. A huma.Group may
// have changed the path or ID, or documented several operations; a hidden
// operation is not documented at all and is listed as it was given.
func (o *Operations) record(mark *operationMark, op *huma.Operation, r Rule) {
	var found []OperationInfo
	for path, documented := range documentedOperations(o.api) {
		if m, ok := documented.Metadata[markKey].(*operationMark); ok && m == mark {
			found = append(found, operationInfo(path, documented, r))
		}
	}
	if len(found) == 0 {
		found = append(found, operationInfo(op.Path, op, r))
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.list = append(o.list, found...)
}

func operationInfo(path string, op *huma.Operation, r Rule) OperationInfo {
	str := func(name string) string {
		s, _ := op.Extensions[name].(string)
		return s
	}
	return OperationInfo{
		ID: op.OperationID, Method: op.Method, Path: path, Summary: op.Summary,
		Permission: str(extMCPPermission), Public: r.kind == rulePublic,
		MCPClass: str(extMCPClass), MCPTool: str(extMCPTool),
	}
}

// documentedOperations yields the path and operation of everything in api's
// OpenAPI document.
func documentedOperations(api huma.API) func(yield func(string, *huma.Operation) bool) {
	return func(yield func(string, *huma.Operation) bool) {
		for path, item := range api.OpenAPI().Paths {
			for _, op := range []*huma.Operation{item.Get, item.Put, item.Post, item.Delete, item.Options, item.Head, item.Patch, item.Trace} {
				if op != nil && !yield(path, op) {
					return
				}
			}
		}
	}
}

// List returns a copy of the operations registered with [Add], sorted by ID.
func (o *Operations) List() []OperationInfo {
	o.mu.RLock()
	list := slices.Clone(o.list)
	o.mu.RUnlock()
	slices.SortFunc(list, func(a, b OperationInfo) int {
		return strings.Compare(a.ID, b.ID)
	})
	return list
}

// Check returns [ErrUnregistered], wrapped, naming the operations of the
// API's OpenAPI document that were not registered with [Add], by this or
// another registry: those have no rule and nothing protects them. Call it
// after the last registration and fail start-up (or a test) on an error.
//
// It covers the whole document, also when the registry was made for a
// huma.Group. Operations that are not in the document cannot be seen: hidden
// ones and handlers added to the router directly. Operations that huma
// generates itself, such as the PATCH of its autopatch package, are reported.
func (o *Operations) Check() error {
	var found []string
	for path, op := range documentedOperations(o.api) {
		if _, ok := op.Metadata[markKey].(*operationMark); !ok {
			found = append(found, fmt.Sprintf("%s %s (%s)", op.Method, path, op.OperationID))
		}
	}
	if len(found) == 0 {
		return nil
	}
	slices.Sort(found)
	return fmt.Errorf("%w: %s", ErrUnregistered, strings.Join(found, ", "))
}
