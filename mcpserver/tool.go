package mcpserver

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// ErrInvalidTool is returned, wrapped, by [New] when a [Tool] cannot be
// served: a missing or duplicate name, no class, an unknown method, a path
// whose placeholders do not match its path parameters, or an input schema
// that does not resolve.
var ErrInvalidTool = errors.New("mcpserver: invalid tool")

// Class says what a tool does to the application's data. It sets the
// tool's MCP annotations, the tag at the start of its description and its
// entry in [Server.Markdown]. The zero Class is not a class: [New] refuses
// a tool without one, so a forgotten class never claims to be read-only.
//
// The set is open: any lowercase name made of letters, digits and
// underscores is a Class, but [New] only serves a tool whose class is one
// of the predefined classes or was declared with [WithClassTraits].
type Class string

// The predefined classes.
const (
	// ClassRead reads data and changes nothing (readOnlyHint).
	ClassRead Class = "read"
	// ClassWrite creates or changes data.
	ClassWrite Class = "write"
	// ClassDestructive removes or reverses data (destructiveHint).
	ClassDestructive Class = "destructive"
	// ClassSensitiveRead reads data and changes nothing, but the data is
	// sensitive (secrets, personal data). It is read-only for the MCP
	// annotations, tagged in the description, and a convenient hook for a
	// [ToolFilter] that keeps such tools out of most callers' lists.
	ClassSensitiveRead Class = "sensitive_read"
	// ClassExcluded marks an operation that must never be offered. [New]
	// checks the tool and then drops it: it is not listed, not callable and
	// not in [Server.Tools] or [Server.Markdown]. Use it to keep a
	// deny-list next to the tools it denies. [FromOpenAPI] builds no input
	// schema for such an operation.
	ClassExcluded Class = "excluded"
)

// ClassTraits says how a [Class] shows up in MCP.
type ClassTraits struct {
	// Tag starts the description of the tool, such as "[read-only]". Empty
	// adds no tag.
	Tag string
	// ReadOnly sets readOnlyHint, and means a too large answer is an error
	// rather than a success without a body.
	ReadOnly bool
	// Destructive sets destructiveHint.
	Destructive bool
}

// predefined returns the traits of a predefined class. ClassExcluded has
// none: an excluded tool is never shown.
func predefined(c Class) (ClassTraits, bool) {
	switch c {
	case ClassRead:
		return ClassTraits{Tag: "[read-only]", ReadOnly: true}, true
	case ClassWrite:
		return ClassTraits{Tag: "[changes data]"}, true
	case ClassDestructive:
		return ClassTraits{Tag: "[DESTRUCTIVE: removes or reverses data]", Destructive: true}, true
	case ClassSensitiveRead:
		return ClassTraits{Tag: "[read-only, sensitive data]", ReadOnly: true}, true
	case ClassExcluded:
		return ClassTraits{}, true
	}
	return ClassTraits{}, false
}

// String returns the class name, "" for the zero Class.
func (c Class) String() string { return string(c) }

// Valid reports whether c is a well-formed class name: 1 to 32 lowercase
// ASCII letters, digits and underscores, starting with a letter. It does
// not say whether a server can serve it; see [WithClassTraits].
func (c Class) Valid() bool {
	if len(c) == 0 || len(c) > 32 || c[0] < 'a' || c[0] > 'z' {
		return false
	}
	for i := range len(c) {
		ch := c[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '_' {
			return false
		}
	}
	return true
}

// ParseClass returns the predefined Class named by s ("read", "write",
// "destructive", "sensitive_read" or "excluded", in any case). It reports
// false for any other string, including a custom class name.
func ParseClass(s string) (Class, bool) {
	c := Class(strings.ToLower(strings.TrimSpace(s)))
	if _, ok := predefined(c); ok {
		return c, true
	}
	return "", false
}

// The places a [Param] can go in the HTTP request.
const (
	// InPath fills the {Name} placeholder of [Tool.Path], path-escaped.
	InPath = "path"
	// InQuery adds a query parameter; an array argument repeats it.
	InQuery = "query"
	// InHeader sets the HTTP header named by [Param.Header].
	InHeader = "header"
)

// Param maps one tool argument to the HTTP request.
type Param struct {
	// Name is the argument name, and the query parameter or path
	// placeholder name.
	Name string
	// In is [InPath], [InQuery] or [InHeader].
	In string
	// Header is the HTTP header an [InHeader] argument sets, such as
	// "If-Match" for the argument "if_match". It is ignored otherwise.
	Header string
}

// Tool is one API operation offered as an MCP tool. Build tools by hand
// (a registry) or with [FromOpenAPI], and serve them with [New].
//
// A call validates its arguments against InputSchema, then maps them to an
// HTTP request: each [Param] fills the path, the query or a header, and the
// "body" argument, when Body is set, is sent verbatim as the request body
// (with FlatBody, the other arguments together make the body).
// Tool is a plain value; [New] copies the tools it is given.
type Tool struct {
	// Name is the MCP tool name: 1 to 128 ASCII letters, digits, '_', '-'
	// or '.'.
	Name string
	// Title is a short human-readable name; it is also the annotations'
	// title.
	Title string
	// Description tells the model what the tool does. The server adds the
	// class tag in front and the permission note at the end.
	Description string
	// Class is required.
	Class Class
	// ApprovalRequired makes the server ask the [Approver] before every
	// call, after the arguments are validated and before the API is
	// called. Without an approver (see [WithApprover]) the call is
	// refused: the tool fails closed. The description says so and the
	// tool's _meta has "mcpserver/approval_required".
	ApprovalRequired bool
	// Method is the HTTP method, such as "GET" or "POST".
	Method string
	// Path is the operation's path with {name} placeholders, such as
	// "/items/{id}", relative to the dispatcher's base.
	Path string
	// Params maps the arguments that are not the body.
	Params []Param
	// Body adds a "body" argument, sent as the JSON request body. When the
	// argument is absent, the request has no body.
	Body bool
	// BodyType is the request's Content-Type for a body; empty means
	// "application/json".
	BodyType string
	// FlatBody, with Body, makes the body's properties top-level arguments
	// instead of one "body" argument: every argument that is not named by a
	// [Param] is a property of the JSON object sent as the request body. The
	// request then always has a body, "{}" when no such argument is given.
	// There is no "body" argument; InputSchema describes the properties
	// itself, and when nil [New] accepts any property. [FromOpenAPI] sets
	// it with [WithFlatBodies].
	FlatBody bool
	// InputSchema is the JSON Schema (2020-12) of the arguments, an object
	// schema. When nil, [New] derives one: every Param a string (path
	// parameters required), and "body" an object.
	InputSchema *jsonschema.Schema
	// Permission names what the API requires for this operation, such as
	// "items:write". It is documentation only: the description ends with
	// it, and it is in the tool's _meta. The API enforces it.
	Permission string
	// OpenWorld marks a tool that reaches outside the application, such as
	// one that fetches a URL (openWorldHint).
	OpenWorld bool
	// Meta is added to the tool's _meta.
	Meta map[string]any
}

// validMethod reports whether a tool may use method m.
func validMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return true
	}
	return false
}

// isNameRune reports whether r is an ASCII letter, digit, '_', '-' or '.'.
func isNameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.'
}

// check reports why t cannot be served.
func (t *Tool) check() error {
	if err := checkName(t.Name); err != nil {
		return err
	}
	if t.Class == "" {
		return fmt.Errorf("%w: tool %q has no class", ErrInvalidTool, t.Name)
	}
	if !t.Class.Valid() {
		return fmt.Errorf("%w: tool %q: invalid class %q", ErrInvalidTool, t.Name, t.Class)
	}
	if !validMethod(t.Method) {
		return fmt.Errorf("%w: tool %q: unknown method %q", ErrInvalidTool, t.Name, t.Method)
	}
	if !strings.HasPrefix(t.Path, "/") {
		return fmt.Errorf("%w: tool %q: path %q does not start with /", ErrInvalidTool, t.Name, t.Path)
	}
	placeholders, err := pathPlaceholders(t.Path)
	if err != nil {
		return fmt.Errorf("tool %q: %w", t.Name, err)
	}
	if t.FlatBody && !t.Body {
		return fmt.Errorf("%w: tool %q: FlatBody needs Body", ErrInvalidTool, t.Name)
	}
	seen := map[string]bool{}
	for _, p := range t.Params {
		if p.Name == "" || (t.Body && !t.FlatBody && p.Name == bodyArg) {
			return fmt.Errorf("%w: tool %q: invalid parameter name %q", ErrInvalidTool, t.Name, p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("%w: tool %q: parameter %q appears twice", ErrInvalidTool, t.Name, p.Name)
		}
		seen[p.Name] = true
		switch p.In {
		case InPath:
			if !placeholders[p.Name] {
				return fmt.Errorf("%w: tool %q: path parameter %q is not in the path %q", ErrInvalidTool, t.Name, p.Name, t.Path)
			}
			delete(placeholders, p.Name)
		case InQuery:
		case InHeader:
			if !validHeaderName(p.Header) {
				return fmt.Errorf("%w: tool %q: parameter %q has an invalid header name %q", ErrInvalidTool, t.Name, p.Name, p.Header)
			}
			if forbiddenHeaderArg(p.Header) {
				return fmt.Errorf("%w: tool %q: parameter %q: header %q is reserved for the caller's credentials and the transport", ErrInvalidTool, t.Name, p.Name, p.Header)
			}
		default:
			return fmt.Errorf("%w: tool %q: parameter %q is in %q, not path, query or header", ErrInvalidTool, t.Name, p.Name, p.In)
		}
	}
	for name := range placeholders {
		return fmt.Errorf("%w: tool %q: the path placeholder {%s} has no path parameter", ErrInvalidTool, t.Name, name)
	}
	return nil
}

// forbiddenHeaderArg reports whether a model-supplied argument may not set
// the header: credentials and transport framing are not the model's to choose.
func forbiddenHeaderArg(name string) bool {
	switch n := strings.ToLower(name); {
	case n == "authorization", n == "proxy-authorization", n == "cookie", n == "host",
		n == "transfer-encoding", n == "connection", n == "te", n == "upgrade", n == "keep-alive",
		n == "proxy-connection", n == "trailer", strings.HasPrefix(n, "content-"):
		return true
	}
	return false
}

// checkName applies the MCP tool name rules.
func checkName(name string) error {
	if name == "" || len(name) > 128 {
		return fmt.Errorf("%w: tool name %q must be 1 to 128 characters", ErrInvalidTool, name)
	}
	for _, r := range name {
		if !isNameRune(r) {
			return fmt.Errorf("%w: tool name %q contains %q: use letters, digits, '_', '-' and '.'", ErrInvalidTool, name, r)
		}
	}
	return nil
}

// pathPlaceholders returns the {name} placeholders of path.
func pathPlaceholders(path string) (map[string]bool, error) {
	out := map[string]bool{}
	for rest := path; ; {
		i := strings.IndexAny(rest, "{}")
		if i < 0 {
			return out, nil
		}
		if rest[i] == '}' {
			return nil, fmt.Errorf("%w: path %q has an unmatched }", ErrInvalidTool, path)
		}
		j := strings.IndexAny(rest[i+1:], "{}")
		if j < 0 || rest[i+1+j] == '{' {
			return nil, fmt.Errorf("%w: path %q has an unmatched {", ErrInvalidTool, path)
		}
		name := rest[i+1 : i+1+j]
		if name == "" || out[name] {
			return nil, fmt.Errorf("%w: path %q has an empty or repeated placeholder", ErrInvalidTool, path)
		}
		out[name] = true
		rest = rest[i+j+2:]
	}
}

// validHeaderName reports whether name is an HTTP header field name (an
// RFC 9110 token).
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !isNameRune(rune(c)) && strings.IndexByte("!#$%&'*+^`|~", c) < 0 {
			return false
		}
	}
	return true
}

// defaultSchema is the input schema of a tool without one.
func defaultSchema(t *Tool) *jsonschema.Schema {
	s := &jsonschema.Schema{
		Type:                 "object",
		Properties:           map[string]*jsonschema.Schema{},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
	for _, p := range t.Params {
		s.Properties[p.Name] = &jsonschema.Schema{Type: "string"}
		if p.In == InPath {
			s.Required = append(s.Required, p.Name)
		}
	}
	if t.Body && t.FlatBody {
		s.AdditionalProperties = nil // any property is a body property
	} else if t.Body {
		s.Properties[bodyArg] = &jsonschema.Schema{Type: "object"}
	}
	return s
}
