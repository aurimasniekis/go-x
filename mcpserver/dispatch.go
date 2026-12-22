package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
)

// DefaultMaxResponseBytes is the default limit of a response body a
// dispatcher keeps: 8 MiB.
const DefaultMaxResponseBytes = 8 << 20

// Dispatcher runs one API request. [InProcess] and [Remote] are the two
// implementations; tests may supply their own.
type Dispatcher interface {
	// Do runs r and returns the API's answer whatever its status. An error
	// means the request did not complete (the API could not be reached, or
	// its handler panicked); an HTTP error status is not an error.
	Do(ctx context.Context, r Request) (Response, error)
}

// Request is one API request made for a tool call.
type Request struct {
	// Method is the HTTP method.
	Method string
	// Path is the escaped path relative to the dispatcher's base, such as
	// "/items/a%2Fb".
	Path string
	// Query holds the query parameters; it may be nil.
	Query url.Values
	// Header holds the request headers: the caller's credentials, the
	// header arguments, Accept and, with a body, Content-Type.
	Header http.Header
	// Body is the request body; nil means none.
	Body []byte
	// Tool is the name of the tool the request is for ("" for a resource).
	Tool string
}

// Response is the API's answer.
type Response struct {
	// Status is the HTTP status code.
	Status int
	// Header holds the response headers.
	Header http.Header
	// Body is the response body, empty when Truncated.
	Body []byte
	// Truncated reports that the body was larger than the dispatcher's
	// limit and was dropped. The operation ran and Status is its real
	// status: a write that succeeded is not reported as failed.
	Truncated bool
}

// DispatchOption configures [InProcess] and [Remote].
type DispatchOption func(*dispatchConfig)

type dispatchConfig struct {
	maxBytes int64
	hook     func(*http.Request, Request)
	prefix   string
}

func newDispatchConfig(opts []DispatchOption) dispatchConfig {
	c := dispatchConfig{maxBytes: DefaultMaxResponseBytes}
	for _, o := range opts {
		o(&c)
	}
	return c
}

// WithMaxResponseBytes limits the response body a dispatcher keeps; a
// larger body is dropped and the [Response] marked Truncated. Zero or less
// means the default, [DefaultMaxResponseBytes].
func WithMaxResponseBytes(n int64) DispatchOption {
	return func(c *dispatchConfig) {
		if n > 0 {
			c.maxBytes = n
		}
	}
}

// WithRequestHook calls hook with every HTTP request just before it is
// sent, with the [Request] it was made from. Use it to add headers (a
// channel marker such as "Via: mcp", a fixed token for stdio) or, in
// process, to set RemoteAddr or context values the application's
// middleware reads. The hook runs on the caller's goroutine and must not
// keep the request.
func WithRequestHook(hook func(r *http.Request, call Request)) DispatchOption {
	return func(c *dispatchConfig) { c.hook = hook }
}

// WithPathPrefix puts prefix, such as "/api/v1", in front of every
// request path. Use it when the tools' paths are relative to an API
// prefix that the handler or base URL does not include.
func WithPathPrefix(prefix string) DispatchOption {
	return func(c *dispatchConfig) { c.prefix = strings.TrimRight(prefix, "/") }
}

// InProcess returns a Dispatcher that serves every request with h, the
// application's own handler, in this goroutine: no listener, no network.
// Pass the full handler, with the application's middleware, so that
// authentication, limits, logging and audit apply as to any HTTP request.
// To mark these requests as MCP calls (for an audit log, say), pass a
// handler that adds a context value and then calls the application's: only
// this Dispatcher's requests go through it, so no client can set the mark.
//
// The request carries the tool call's context, so context values set
// around the MCP endpoint reach h. Its RemoteAddr is that of the MCP HTTP
// request when the call came through [Server.Handler] or [NewHandler], and
// empty otherwise; its Host is "mcp.invalid".
//
// A panic in h or in the [WithRequestHook] function, including
// [http.ErrAbortHandler], is recovered: Do returns a zero [Response] and an
// error, also when h had already written part of its answer, which is
// dropped. If the call's context was canceled or had expired, errors.Is
// matches the context's error too. A [Server] turns the error into an
// "unavailable" tool result and logs the panic with its stack
// ([WithLogger]). A panic in a goroutine that h starts cannot be recovered
// here. The returned Dispatcher is safe for concurrent use if h is.
func InProcess(h http.Handler, opts ...DispatchOption) Dispatcher {
	return &inProcess{h: h, c: newDispatchConfig(opts)}
}

type inProcess struct {
	h http.Handler
	c dispatchConfig
}

// Do implements [Dispatcher].
func (d *inProcess) Do(ctx context.Context, r Request) (resp Response, err error) {
	u := "http://mcp.invalid" + d.c.prefix + r.Path
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	req, err := newRequest(ctx, r, u)
	if err != nil {
		return Response{}, err
	}
	if req.Body == nil {
		req.Body = http.NoBody // as on a server request
	}
	req.RemoteAddr = remoteAddr(ctx)
	req.RequestURI = req.URL.RequestURI()
	// Do runs on a goroutine of the MCP SDK, where nothing above recovers:
	// a panic that leaves this function ends the process.
	defer func() {
		if p := recover(); p != nil {
			resp, err = Response{}, &panicError{value: p, stack: debug.Stack(), ctxErr: ctx.Err()}
		}
	}()
	if d.c.hook != nil {
		d.c.hook(req, r)
	}
	w := &capture{header: http.Header{}, max: d.c.maxBytes}
	d.h.ServeHTTP(w, req)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	resp = Response{Status: w.status, Header: w.header, Truncated: w.truncated}
	if !w.truncated {
		resp.Body = w.buf.Bytes()
	}
	return resp, nil
}

// panicError is a recovered panic of the handler or the request hook.
type panicError struct {
	value  any
	stack  []byte // of the panicking goroutine, for the server's log
	ctxErr error  // the call context's error at the time of the panic
}

func (e *panicError) Error() string { return fmt.Sprintf("%v: %v", errPanic, e.value) }

// Unwrap keeps a canceled or expired call recognizable: a handler such as
// httputil.ReverseProxy panics when its client goes away.
func (e *panicError) Unwrap() []error {
	if e.ctxErr != nil {
		return []error{errPanic, e.ctxErr}
	}
	return []error{errPanic}
}

// newRequest builds the HTTP request of r for url u.
func newRequest(ctx context.Context, r Request, u string) (*http.Request, error) {
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u, body)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: build request: %w", err)
	}
	if r.Header != nil {
		req.Header = r.Header.Clone()
	}
	return req, nil
}

// capture is an http.ResponseWriter that keeps at most max bytes of body.
type capture struct {
	header    http.Header
	status    int
	buf       bytes.Buffer
	max       int64
	truncated bool
}

// Header implements [http.ResponseWriter].
func (c *capture) Header() http.Header { return c.header }

// WriteHeader implements [http.ResponseWriter]; only the first status counts.
func (c *capture) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

// Write implements [http.ResponseWriter], keeping at most max bytes.
func (c *capture) Write(p []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	if c.truncated {
		return len(p), nil
	}
	if int64(c.buf.Len())+int64(len(p)) > c.max {
		c.truncated = true
		c.buf = bytes.Buffer{}
		return len(p), nil
	}
	_, _ = c.buf.Write(p) // a bytes.Buffer write never fails
	return len(p), nil
}

// Flush lets handlers that flush run; there is nothing to flush.
func (c *capture) Flush() {}

// Remote returns a Dispatcher that sends every request to the API at
// baseURL (such as "https://app.example.com/api/v1") with client, or
// [http.DefaultClient] when client is nil. It suits stdio servers that run
// beside the application rather than in it: give the credentials with
// [WithCredentials] or a [WithRequestHook]. The Dispatcher is safe for
// concurrent use.
//
// Remote does not follow redirects: a 3xx answer is returned as the API's
// answer, so credential headers never reach another host. The client is
// copied; the caller's is not changed.
//
// Do returns an error when the request cannot be sent or its body cannot
// be read; the error does not include the response body.
func Remote(baseURL string, client *http.Client, opts ...DispatchOption) Dispatcher {
	if client == nil {
		client = http.DefaultClient
	}
	// Never follow redirects: Go keeps custom headers (an API key) on a
	// cross-host redirect. Copy the client so the caller's is not changed.
	cc := *client
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &remote{base: strings.TrimRight(baseURL, "/"), client: &cc, c: newDispatchConfig(opts)}
}

type remote struct {
	base   string
	client *http.Client
	c      dispatchConfig
}

// Dispatch errors.
var (
	errNotSent = errors.New("mcpserver: the API request could not be completed")
	errPanic   = errors.New("mcpserver: the API handler panicked")
)

// Do implements [Dispatcher].
func (d *remote) Do(ctx context.Context, r Request) (Response, error) {
	u := d.base + d.c.prefix + r.Path
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	req, err := newRequest(ctx, r, u)
	if err != nil {
		return Response{}, err
	}
	if d.c.hook != nil {
		d.c.hook(req, r)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return Response{}, fmt.Errorf("%w: %w", errNotSent, redactURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, d.c.maxBytes+1))
	if err != nil {
		return Response{}, fmt.Errorf("%w: read response: %w", errNotSent, err)
	}
	out := Response{Status: resp.StatusCode, Header: resp.Header}
	if int64(len(b)) > d.c.maxBytes {
		out.Truncated = true
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) // let the connection be reused
	} else {
		out.Body = b
	}
	return out, nil
}

// redactURL strips the request URL from a *url.Error, which would carry
// path and query arguments (and any token a request hook put in the query)
// into logs and [CallInfo].Err. The operation and the cause stay, so
// errors.Is and errors.As still see context errors and timeouts.
func redactURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

type remoteAddrKey struct{}

// withRemoteAddr records the client address of the MCP HTTP request.
func withRemoteAddr(ctx context.Context, addr string) context.Context {
	return context.WithValue(ctx, remoteAddrKey{}, addr)
}

func remoteAddr(ctx context.Context) string {
	a, _ := ctx.Value(remoteAddrKey{}).(string)
	return a
}
