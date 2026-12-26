package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Errors of New and of resource reads.
var (
	errNoDispatcher    = errors.New("mcpserver: no dispatcher")
	errInvalidResource = errors.New("mcpserver: invalid resource")
	errRead            = errors.New("mcpserver: resource")
)

// ErrInvalidOption is returned, wrapped, when an option is invalid: by
// [New] when [WithClassTraits] names a predefined or malformed class or
// [WithDefaultIfMatch] is not a header value, and by [FromOpenAPI] when
// [WithPermissionExtension] is not an extension name of its own.
var ErrInvalidOption = errors.New("mcpserver: invalid option")

// Server is an MCP server whose tools are API operations. Build it with
// [New]; it is immutable afterwards and safe for concurrent use. Serve it
// with [Server.Handler] (streamable HTTP), [Server.ServeStdio], or any SDK
// transport through [Server.MCP]. The zero Server is not usable.
type Server struct {
	mcp       *mcp.Server
	tools     []Tool
	resources []Resource
	d         Dispatcher
	c         config
	byName    map[string]*boundTool
}

// Limiter limits tool calls per key. Allow reports whether one more call
// for key may run now and, when not, how long until one may. A limiter
// such as the one in go-x ratelimit satisfies it. It must be safe for
// concurrent use.
type Limiter interface {
	Allow(key string) (bool, time.Duration)
}

// Shape selects how a successful API answer becomes a tool result. Errors
// that never reach the API (invalid arguments, rate limits, an unreachable
// API) are always [ErrorResult]s.
type Shape int

const (
	// ShapeBody is the default: it returns the API's JSON object body as the
	// structured result. A failed call is a tool error whose structured
	// content is {"error":{"code","message","status","details"}}.
	ShapeBody Shape = iota
	// ShapeEnvelope returns {"status","etag","location","request_id",
	// "body","truncated"} for every answer, success or not; an HTTP error
	// status sets isError.
	ShapeEnvelope
)

// Outcome is how a tool call ended, as reported to an [Observer].
type Outcome string

// The outcomes.
const (
	// OutcomeOK: the API answered 2xx.
	OutcomeOK Outcome = "ok"
	// OutcomeInvalid: the arguments did not match the schema; the API was
	// not called.
	OutcomeInvalid Outcome = "invalid"
	// OutcomeRateLimited: the [Limiter] refused the call.
	OutcomeRateLimited Outcome = "rate_limited"
	// OutcomeDenied: the API answered 401 or 403.
	OutcomeDenied Outcome = "denied"
	// OutcomeError: the API answered another error status (outside 2xx),
	// or, for [ObserveCalls], the tool failed.
	OutcomeError Outcome = "error"
	// OutcomeUnavailable: the request did not complete (see [Dispatcher]).
	OutcomeUnavailable Outcome = "unavailable"
	// OutcomeRefused: the [Approver] refused the call, or the tool needs
	// approval and there is none; the API was not called.
	OutcomeRefused Outcome = "refused"
	// OutcomeHeld: the [Approver] held the call for a decision; the API
	// was not called.
	OutcomeHeld Outcome = "held"
)

// CallInfo describes one finished tool call. It never holds arguments,
// results or credentials, so it is safe to log and audit.
type CallInfo struct {
	// Tool is the tool name.
	Tool string
	// Class is the tool's class; zero for tools that [ObserveCalls] sees
	// on a server it did not build.
	Class Class
	// Outcome is how the call ended.
	Outcome Outcome
	// Status is the API's HTTP status, or 0 when the API was not called.
	Status int
	// Duration is the time the call took.
	Duration time.Duration
	// Err is the dispatch error behind OutcomeUnavailable or, for
	// [ObserveCalls], the protocol error of a failed call.
	Err error
}

// Observer is told about every tool call when it ends: use it for audit
// logs and metrics. It runs on the call's goroutine, so it should return
// quickly, and it may be called concurrently.
type Observer func(ctx context.Context, c CallInfo)

// Resource is a read-only MCP resource whose content is the answer of a GET
// request to the API, made with the caller's credentials.
type Resource struct {
	// URI identifies the resource, such as "app://me".
	URI string
	// Name is the resource's short name.
	Name string
	// Title is its human-readable name.
	Title string
	// Description tells the model what it holds and when to read it.
	Description string
	// MIMEType is the content type; empty means "application/json".
	MIMEType string
	// Path is the API path to GET, relative to the dispatcher's base.
	Path string
	// Query holds the query parameters of the GET.
	Query url.Values
}

// Option configures [New].
type Option func(*config)

type config struct {
	instructions string
	credentials  func(context.Context, *mcp.CallToolRequest) http.Header
	limiter      Limiter
	limitKey     func(context.Context, *mcp.CallToolRequest) string
	observer     Observer
	shape        Shape
	errorMapper  func(Tool, Response) *mcp.CallToolResult
	resources    []Resource
	logger       *slog.Logger
	now          func() time.Time
	approver     Approver
	filter       ToolFilter
	can          func(ctx context.Context, permission string) bool
	traits       map[Class]ClassTraits
	ifMatch      string
	optErr       error
}

// WithInstructions sets the server instructions sent to the client at
// initialization. The default is none.
func WithInstructions(s string) Option {
	return func(c *config) { c.instructions = s }
}

// WithCredentials sets the function that returns the headers carrying the
// caller's credentials for an API request. The default forwards the
// Authorization header of the MCP HTTP request, and sends none over stdio
// or in-memory transports. Return a fixed Authorization header for a stdio
// server that acts with one token.
//
// The function also runs for resource reads, with a request whose Params
// is non-nil but empty (no tool name, no arguments); Session and Extra are
// those of the read. It must not panic: the SDK does not recover handlers.
func WithCredentials(f func(ctx context.Context, req *mcp.CallToolRequest) http.Header) Option {
	return func(c *config) { c.credentials = f }
}

// WithLimiter limits tool calls with l, per the key that key returns. A
// nil key uses a SHA-256 hash of the MCP request's Authorization header
// (never the token itself), so calls without one share a key. A refused
// call is a "rate_limited" tool error that says when to retry. The default
// is no limit.
func WithLimiter(l Limiter, key func(ctx context.Context, req *mcp.CallToolRequest) string) Option {
	return func(c *config) { c.limiter, c.limitKey = l, key }
}

// WithObserver calls o after every tool call. The default is none.
func WithObserver(o Observer) Option {
	return func(c *config) { c.observer = o }
}

// WithResultShape selects the shape of tool results; the default is
// [ShapeBody].
func WithResultShape(s Shape) Option {
	return func(c *config) { c.shape = s }
}

// WithErrorMapper lets f turn an API error answer (any status outside
// 2xx) into the tool result, in either [Shape], for APIs whose error bodies need their own
// reading. When f returns nil, the default mapping applies. The default
// mapper reads RFC 9457 problem details, {"error":{"code","message"}} and
// {"code","message"} bodies.
func WithErrorMapper(f func(t Tool, r Response) *mcp.CallToolResult) Option {
	return func(c *config) { c.errorMapper = f }
}

// WithResource adds a read-only resource. It may be given more than once.
// Reads go through the dispatcher with the [WithCredentials] headers, but
// the [Limiter] and the [Observer] apply to tool calls only, so a resource
// read is neither limited nor reported.
func WithResource(r Resource) Option {
	return func(c *config) { c.resources = append(c.resources, r) }
}

// WithLogger logs tool calls and resource reads whose request did not
// complete, at warning level, or at error level with the stack trace when
// [InProcess] recovered a panic, and passes the logger to the SDK server.
// Arguments, results and credentials are never logged; a panic value is
// logged as the handler raised it. The default is silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}

// WithClock sets the clock that times calls for [CallInfo].Duration; the
// default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

// WithApprover sets the [Approver] consulted before a call of a tool with
// [Tool].ApprovalRequired. The default is none, which refuses such calls.
func WithApprover(a Approver) Option {
	return func(c *config) { c.approver = a }
}

// WithToolFilter sets the filter that decides which tools a caller sees:
// it applies to tools/list, which leaves out the tools it rejects, and to
// tools/call, which answers a rejected tool as an unknown tool (a protocol
// error). The default offers every tool. See [ToolFilter]. With
// [WithPermissionFilter] as well, a tool must pass both.
func WithToolFilter(f ToolFilter) Option {
	return func(c *config) { c.filter = f }
}

// WithPermissionFilter offers each caller only the tools whose
// [Tool].Permission can grants to the caller behind ctx, such as an RBAC
// check of the principal in the request context. It applies where
// [WithToolFilter] does: tools/list leaves a refused tool out, tools/call
// answers it as an unknown tool, and [Server.ToolsFor] omits it. With both
// options a tool must pass both, in whichever order they are given.
//
// can is called for every tool, with an empty permission for a tool that has
// none, the convention of go-x humakit's Authorizer. An RBAC check that knows
// no "" permission therefore hides such tools; return true for "" to offer
// them.
//
// Like a [ToolFilter], can narrows what the model is offered and is not
// authorization (the API still checks every call). It must be safe for
// concurrent use and fast. A panic is recovered and logged, and hides the
// tool. The default, also for a nil can, offers every tool.
func WithPermissionFilter(can func(ctx context.Context, permission string) bool) Option {
	return func(c *config) { c.can = can }
}

// WithClassTraits declares how a custom [Class] shows up in MCP, so tools
// of that class can be served. It may be given more than once. [New]
// returns an error wrapping [ErrInvalidOption] when class is not
// [Class.Valid], is one of the predefined classes, or t is both ReadOnly
// and Destructive.
func WithClassTraits(class Class, t ClassTraits) Option {
	return func(c *config) {
		if _, builtin := predefined(class); builtin || !class.Valid() {
			c.optErr = fmt.Errorf("%w: cannot declare the class %q", ErrInvalidOption, class)
			return
		}
		if t.ReadOnly && t.Destructive {
			c.optErr = fmt.Errorf("%w: the class %q is both ReadOnly and Destructive", ErrInvalidOption, class)
			return
		}
		if c.traits == nil {
			c.traits = map[Class]ClassTraits{}
		}
		c.traits[class] = t
	}
}

// WithDefaultIfMatch gives write tools a value for the If-Match header,
// usually "*", which RFC 9110 reads as "any current version". It applies to
// every tool that has an [InHeader] parameter for If-Match (with
// [FromOpenAPI], the "if_match" argument) and whose class is not ReadOnly:
// when a call leaves the argument out, or gives it empty or null, the
// request carries value. A value the call gives is always sent as it is.
//
// New then drops the argument from those tools' required arguments and sets
// value as the "default" of its schema, so the model can see it. Tools
// without the parameter, read-only tools and resource reads are unchanged.
// "*" gives up the protection against lost updates for calls that omit the
// argument; leave the option out to make the model send the version it read.
//
// The default is none, as is an empty value. [New] returns an error
// wrapping [ErrInvalidOption] when value contains control characters.
func WithDefaultIfMatch(value string) Option {
	return func(c *config) {
		if !validHeaderValue(value) {
			c.optErr = fmt.Errorf("%w: the default If-Match contains control characters", ErrInvalidOption)
			return
		}
		c.ifMatch = value
	}
}

// traitsOf returns the traits of class c and whether the server knows it.
func (c *config) traitsOf(class Class) (ClassTraits, bool) {
	if t, ok := predefined(class); ok {
		return t, true
	}
	t, ok := c.traits[class]
	return t, ok
}

// boundTool is a tool with its resolved schema.
type boundTool struct {
	Tool
	schema  *jsonschema.Resolved
	traits  ClassTraits
	ifMatch string // the If-Match of a call that has none, or ""
}

// New builds a server with one MCP tool per tool, dispatched with d, and
// the resources of [WithResource]. Tools are listed by name.
//
// It returns an error wrapping [ErrInvalidTool] when a tool is invalid
// (see [Tool]) or two tools share a name, and an error when d is nil or a
// resource has no URI or path. impl names the server to clients; nil means
// {Name: "mcpserver"}.
func New(impl *mcp.Implementation, tools []Tool, d Dispatcher, opts ...Option) (*Server, error) {
	if d == nil {
		return nil, errNoDispatcher
	}
	c := config{now: time.Now}
	for _, o := range opts {
		o(&c)
	}
	if c.optErr != nil {
		return nil, c.optErr
	}
	if c.credentials == nil {
		c.credentials = forwardAuthorization
	}
	if c.limiter != nil && c.limitKey == nil {
		c.limitKey = authorizationKey
	}
	if impl == nil {
		impl = &mcp.Implementation{Name: "mcpserver"}
	}
	s := &Server{d: d, c: c}
	bound := make([]*boundTool, 0, len(tools))
	names := map[string]bool{}
	for i := range tools {
		traits, known := c.traitsOf(tools[i].Class)
		ifMatch := c.ifMatch
		if traits.ReadOnly {
			ifMatch = ""
		}
		b, err := bind(tools[i], ifMatch)
		if err != nil {
			return nil, err
		}
		if !known {
			return nil, fmt.Errorf("%w: tool %q: unknown class %q; declare it with WithClassTraits", ErrInvalidTool, b.Name, b.Class)
		}
		b.traits = traits
		if names[b.Name] {
			return nil, fmt.Errorf("%w: two tools are named %q", ErrInvalidTool, b.Name)
		}
		names[b.Name] = true
		if b.Class == ClassExcluded {
			continue
		}
		bound = append(bound, b)
	}
	slices.SortFunc(bound, func(a, b *boundTool) int { return strings.Compare(a.Name, b.Name) })
	for _, r := range c.resources {
		if r.URI == "" || !strings.HasPrefix(r.Path, "/") {
			return nil, fmt.Errorf("%w: resource %q needs a URI and a path starting with /", errInvalidResource, r.URI)
		}
	}

	so := &mcp.ServerOptions{Instructions: c.instructions, Logger: c.logger}
	if c.filtered() {
		// One page: a next-page cursor encodes the last tool name of the
		// page, which would leak the name of a tool the filter hides.
		so.PageSize = math.MaxInt32 // not MaxInt: the SDK adds to it
	}
	s.mcp = mcp.NewServer(impl, so)
	s.byName = make(map[string]*boundTool, len(bound))
	for _, b := range bound {
		s.tools = append(s.tools, b.Tool)
		s.byName[b.Name] = b
		s.mcp.AddTool(mcpTool(b), s.handler(b))
	}
	if c.filtered() {
		s.mcp.AddReceivingMiddleware(s.filterMiddleware())
	}
	for _, r := range c.resources {
		s.resources = append(s.resources, r)
		s.mcp.AddResource(&mcp.Resource{
			URI: r.URI, Name: r.Name, Title: r.Title, Description: r.Description, MIMEType: mimeOr(r.MIMEType),
		}, s.resourceHandler(r))
	}
	return s, nil
}

// bind checks t, copies it, applies the default If-Match ifMatch ("" for
// none) and resolves its schema.
func bind(t Tool, ifMatch string) (*boundTool, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	t.Params = slices.Clone(t.Params)
	t.Meta = maps.Clone(t.Meta)
	if t.InputSchema == nil {
		t.InputSchema = defaultSchema(&t)
	} else {
		t.InputSchema = t.InputSchema.CloneSchemas()
	}
	if t.InputSchema.Type != "object" {
		return nil, fmt.Errorf("%w: tool %q: the input schema must have type object", ErrInvalidTool, t.Name)
	}
	if !defaultIfMatch(&t, ifMatch) {
		ifMatch = ""
	}
	res, err := t.InputSchema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("%w: tool %q: input schema: %w", ErrInvalidTool, t.Name, err)
	}
	return &boundTool{Tool: t, schema: res, ifMatch: ifMatch}, nil
}

// defaultIfMatch makes the If-Match arguments of t, whose schema is already
// a copy, optional with the default value, and reports whether t has one.
func defaultIfMatch(t *Tool, value string) bool {
	if value == "" {
		return false
	}
	found := false
	for _, p := range t.Params {
		if p.In != InHeader || !strings.EqualFold(p.Header, headerIfMatch) {
			continue
		}
		found = true
		// The clone shares the slice's array with the caller's schema.
		t.InputSchema.Required = slices.DeleteFunc(slices.Clone(t.InputSchema.Required),
			func(name string) bool { return name == p.Name })
		if prop := t.InputSchema.Properties[p.Name]; prop != nil {
			prop.Default, _ = json.Marshal(value) // a string always marshals
		}
	}
	return found
}

// description is the MCP description of t.
func description(t *Tool, tag string) string {
	d := tag
	if s := strings.TrimSpace(t.Description); s != "" {
		if d != "" {
			d += " "
		}
		d += s
		if t.Permission != "" && !strings.HasSuffix(s, ".") {
			d += "."
		}
	}
	if t.Permission != "" {
		d += " Requires the " + t.Permission + " permission."
	}
	if t.ApprovalRequired {
		d += " Needs approval before it runs."
	}
	return strings.TrimSpace(d)
}

const headerIfMatch = "If-Match"

// Meta keys the server sets on every tool.
const (
	metaClass      = "mcpserver/class"
	metaPermission = "mcpserver/permission"
	metaApproval   = "mcpserver/approval_required"
)

func mcpTool(b *boundTool) *mcp.Tool {
	destructive := b.traits.Destructive
	openWorld := b.OpenWorld
	meta := mcp.Meta{}
	maps.Copy(meta, b.Meta)
	meta[metaClass] = b.Class.String()
	if b.Permission != "" {
		meta[metaPermission] = b.Permission
	}
	if b.ApprovalRequired {
		meta[metaApproval] = true
	}
	return &mcp.Tool{
		Name:        b.Name,
		Title:       b.Title,
		Description: description(&b.Tool, b.traits.Tag),
		InputSchema: b.InputSchema,
		Meta:        meta,
		Annotations: &mcp.ToolAnnotations{
			Title:           b.Title,
			ReadOnlyHint:    b.traits.ReadOnly,
			DestructiveHint: &destructive,
			IdempotentHint:  b.traits.ReadOnly || b.Method == http.MethodPut || b.Method == http.MethodDelete,
			OpenWorldHint:   &openWorld,
		},
	}
}

func mimeOr(m string) string {
	if m == "" {
		return "application/json"
	}
	return m
}

// forwardAuthorization is the default credentials function.
func forwardAuthorization(_ context.Context, req *mcp.CallToolRequest) http.Header {
	h := http.Header{}
	if v := authorization(req); len(v) > 0 {
		h["Authorization"] = slices.Clone(v)
	}
	return h
}

func authorization(req *mcp.CallToolRequest) []string {
	if req == nil {
		return nil
	}
	if x := req.GetExtra(); x != nil && x.Header != nil {
		return x.Header.Values("Authorization")
	}
	return nil
}

// authorizationKey is the default limiter key.
func authorizationKey(_ context.Context, req *mcp.CallToolRequest) string {
	sum := sha256.Sum256([]byte(strings.Join(authorization(req), "\n")))
	return hex.EncodeToString(sum[:16])
}

// MCP returns the SDK server, to serve over any SDK transport or to hand
// to mcpbridge. Do not add tools to it after serving has started.
func (s *Server) MCP() *mcp.Server { return s.mcp }

// Tools returns a copy of the tools, sorted by name, each with the input
// schema the server uses.
func (s *Server) Tools() []Tool {
	out := make([]Tool, len(s.tools))
	for i := range s.tools {
		t := s.tools[i]
		t.Params = slices.Clone(t.Params)
		t.Meta = maps.Clone(t.Meta)
		t.InputSchema = t.InputSchema.CloneSchemas()
		out[i] = t
	}
	return out
}

// ServeStdio serves the server over standard input and output until ctx
// is done or the client disconnects. Credentials come from
// [WithCredentials] or the dispatcher, since stdio has no HTTP headers.
func (s *Server) ServeStdio(ctx context.Context) error {
	if err := s.mcp.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("mcpserver: stdio: %w", err)
	}
	return nil
}

// handler returns the MCP handler of tool b.
func (s *Server) handler(b *boundTool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		start := s.c.now()
		info := CallInfo{Tool: b.Name, Class: b.Class}
		res := s.call(ctx, b, req, &info)
		if s.c.observer != nil {
			info.Duration = s.c.now().Sub(start)
			s.c.observer(ctx, info)
		}
		return res, nil
	}
}

// call runs one tool call and fills info.
func (s *Server) call(ctx context.Context, b *boundTool, req *mcp.CallToolRequest, info *CallInfo) *mcp.CallToolResult {
	if s.c.limiter != nil {
		if ok, wait := s.c.limiter.Allow(s.c.limitKey(ctx, req)); !ok {
			info.Outcome = OutcomeRateLimited
			secs := int64((wait + time.Second - 1) / time.Second)
			return ErrorResult(CodeRateLimited, fmt.Sprintf("too many tool calls; retry in %d seconds", secs),
				map[string]any{"retry_after": secs})
		}
	}
	var raw json.RawMessage
	if req != nil && req.Params != nil {
		raw = req.Params.Arguments
	}
	args, err := parseArgs(raw, b.schema)
	if err == nil {
		var r Request
		r, err = buildRequest(&b.Tool, args)
		if err == nil {
			if b.ifMatch != "" && r.Header.Get(headerIfMatch) == "" {
				r.Header.Set(headerIfMatch, b.ifMatch)
			}
			if res := s.approve(ctx, b, req, raw, info); res != nil {
				return res
			}
			return s.dispatch(ctx, b, req, r, info)
		}
	}
	info.Outcome = OutcomeInvalid
	return ErrorResult(CodeInvalidArguments, err.Error(), nil)
}

// logIncomplete logs a request that did not complete; key and name say
// which tool or resource it was for.
func (s *Server) logIncomplete(ctx context.Context, err error, key, name string) {
	if s.c.logger == nil {
		return
	}
	if pe, ok := errors.AsType[*panicError](err); ok {
		s.c.logger.ErrorContext(ctx, "mcpserver: API handler panicked", key, name, "error", err.Error(), "stack", string(pe.stack))
		return
	}
	s.c.logger.WarnContext(ctx, "mcpserver: API request did not complete", key, name, "error", err.Error())
}

func (s *Server) dispatch(ctx context.Context, b *boundTool, req *mcp.CallToolRequest, r Request, info *CallInfo) *mcp.CallToolResult {
	for k, v := range s.c.credentials(ctx, req) {
		// Caller credentials always win over tool header arguments.
		r.Header[http.CanonicalHeaderKey(k)] = slices.Clone(v)
	}
	resp, err := s.d.Do(ctx, r)
	if err != nil {
		info.Outcome, info.Err = OutcomeUnavailable, err
		s.logIncomplete(ctx, err, "tool", b.Name)
		return ErrorResult(CodeUnavailable, "the API request did not complete; try again later", nil)
	}
	info.Status = resp.Status
	switch {
	case resp.Status >= 200 && resp.Status < 300:
		info.Outcome = OutcomeOK
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		info.Outcome = OutcomeDenied
	default:
		info.Outcome = OutcomeError
	}
	return s.result(&b.Tool, resp)
}

// resourceHandler reads r through the dispatcher.
func (s *Server) resourceHandler(r Resource) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		h := http.Header{"Accept": {"application/json"}}
		// A credentials function written for tool calls may read
		// req.Params, so the request is never nil and Params never is.
		callReq := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}
		if req != nil {
			callReq.Session, callReq.Extra = req.Session, req.Extra
		}
		for k, v := range s.c.credentials(ctx, callReq) {
			h[http.CanonicalHeaderKey(k)] = slices.Clone(v)
		}
		resp, err := s.d.Do(ctx, Request{Method: http.MethodGet, Path: r.Path, Query: r.Query, Header: h})
		if err != nil {
			s.logIncomplete(ctx, err, "resource", r.URI)
			return nil, fmt.Errorf("%w: reading %s: the API request did not complete", errRead, r.URI)
		}
		if resp.Status < 200 || resp.Status > 299 {
			return nil, fmt.Errorf("%w: reading %s failed with HTTP %d", errRead, r.URI, resp.Status)
		}
		if resp.Truncated {
			return nil, fmt.Errorf("%w: reading %s: the answer is too large", errRead, r.URI)
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
			URI: r.URI, MIMEType: mimeOr(r.MIMEType), Text: string(bytes.TrimSpace(resp.Body)),
		}}}, nil
	}
}
