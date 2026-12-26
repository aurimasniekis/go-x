package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// HandlerOptions configures [Server.Handler] and [NewHandler]. The zero
// value fails closed: with no Authenticate, every request is refused with
// 401 unless AllowUnauthenticated is set. Every protection is on; only
// DisableCrossOriginProtection turns one off.
type HandlerOptions struct {
	// Authenticate checks the request's credentials, usually its bearer
	// token, before any MCP processing. When it returns false the answer is
	// 401 with a WWW-Authenticate challenge. Nil refuses every request
	// unless AllowUnauthenticated is true.
	Authenticate func(r *http.Request) bool
	// AllowUnauthenticated lets requests through when Authenticate is nil,
	// for a handler mounted behind the application's own authentication
	// middleware. It has no effect when Authenticate is set.
	AllowUnauthenticated bool
	// ResourceMetadata is the URL of the RFC 9728 protected resource
	// metadata, named in the challenge so OAuth clients can find the
	// authorization server. Empty leaves it out.
	ResourceMetadata string
	// Scopes are named in the challenge's scope parameter, if any.
	Scopes []string
	// Realm is the challenge's realm; empty means "mcp".
	Realm string
	// MaxRequestBytes limits a request body; a larger one is refused with
	// 413. Zero means the SDK's default (4 MiB).
	MaxRequestBytes int64
	// MinProtocolVersion is the oldest MCP protocol version the endpoint
	// accepts in the Mcp-Protocol-Version header, such as "2025-06-18".
	// An older or malformed version is refused with 400 before any MCP
	// processing. A request without the header counts as 2025-03-26, as
	// the MCP specification says, so it is refused when the floor is newer;
	// only the initialize request, which has no header, passes. Empty
	// checks nothing. A value that is not a YYYY-MM-DD date makes
	// [NewHandler] and [Server.Handler] panic (a programmer error).
	MinProtocolVersion string
	// TrustedOrigins are origins (such as "https://app.example.com") whose
	// browser requests are allowed although they are cross-origin.
	TrustedOrigins []string
	// DisableCrossOriginProtection turns the cross-origin check off, so a
	// request is not refused for its Origin or Sec-Fetch-Site header, and
	// TrustedOrigins has no effect. False, the default, keeps the check.
	//
	// It is safe only for an endpoint that never accepts cookies or other
	// ambient credentials (HTTP Basic or Digest authentication, TLS client
	// certificates, trust in the client's address or network), neither in
	// Authenticate nor in middleware in front of the handler. A browser
	// supplies those by itself on requests that any web page makes, so
	// without the check a hostile page could call tools as the user. A
	// bearer token in the Authorization header is sent only by code that
	// holds it, so an endpoint that accepts nothing else loses nothing. An
	// endpoint that anyone who reaches it may call is not safe either: the
	// page reaches it from the user's network.
	//
	// Set it when valid clients are refused with 403 because their Origin
	// differs from the Host, such as web applications on other origins, or
	// any browser client behind a proxy that rewrites Host.
	DisableCrossOriginProtection bool
}

// Handler serves the server over streamable HTTP. See [NewHandler].
func (s *Server) Handler(o HandlerOptions) http.Handler { return NewHandler(s.mcp, o) }

// NewHandler serves srv, any SDK server, over streamable HTTP with these
// protections, for servers whose tools are not API operations (typed SDK
// tools) as much as for [Server]:
//
//   - Stateless, with plain JSON answers: every POST stands alone, so no
//     session outlives a revoked credential; GET and DELETE are 405.
//   - Authenticate runs first (nil refuses everything unless
//     AllowUnauthenticated is set); a refusal is 401 with
//     "WWW-Authenticate: Bearer realm=..., resource_metadata=..., scope=...".
//   - Cross-origin browser requests are refused with 403
//     ([http.CrossOriginProtection], by Sec-Fetch-Site and Origin), except
//     from TrustedOrigins. DisableCrossOriginProtection turns this off.
//   - JSON-RPC batches (a body starting with '[') are refused with 400: one
//     request would carry many tool calls past a per-call rate limit.
//   - The SDK's DNS-rebinding check is off. It refuses a loopback
//     connection with another Host, which is every request through a
//     reverse proxy; the credential check and the cross-origin refusal
//     cover what it protects against (the credential check alone under
//     DisableCrossOriginProtection).
//
// When an [httpserver.Group] serves the handler, an open subscriptions/listen
// request ends as soon as the group starts to shut down ([httpserver.Draining]),
// so subscribers do not hold up the drain; a running tools/call is never
// canceled by it. Outside a group nothing changes. For this, NewHandler adds
// a receiving middleware to srv.
//
// Refusals are RFC 9457 problem details (application/problem+json). The
// client address of the request reaches [InProcess] dispatches. The
// handler is safe for concurrent use. It panics when MinProtocolVersion is
// set but not a YYYY-MM-DD date. An invalid entry in TrustedOrigins
// is ignored.
func NewHandler(srv *mcp.Server, o HandlerOptions) http.Handler {
	if _, err := time.Parse(time.DateOnly, o.MinProtocolVersion); o.MinProtocolVersion != "" && err != nil {
		panic(fmt.Sprintf("mcpserver: invalid HandlerOptions.MinProtocolVersion %q: want a YYYY-MM-DD date", o.MinProtocolVersion))
	}
	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        o.MaxRequestBytes,
	})
	srv.AddReceivingMiddleware(endListenOnDrain)
	challenge := challengeOf(o)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (o.Authenticate == nil && !o.AllowUnauthenticated) || (o.Authenticate != nil && !o.Authenticate(r)) {
			w.Header().Set("WWW-Authenticate", challenge)
			problem(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if o.MinProtocolVersion != "" {
			v := r.Header.Get("Mcp-Protocol-Version")
			if v == "" && !isInitialize(r, o.MaxRequestBytes) {
				v = assumedProtocolVersion
			}
			if v != "" && !protocolAtLeast(v, o.MinProtocolVersion) {
				problem(w, http.StatusBadRequest, "the MCP endpoint needs protocol version "+o.MinProtocolVersion+" or later")
				return
			}
		}
		if r.Method == http.MethodPost && r.Body != nil {
			br := bufio.NewReader(r.Body)
			first, ok := firstNonSpace(br)
			if !ok && br.Buffered() >= maxLeadingSpace {
				problem(w, http.StatusBadRequest, "the request body starts with too much whitespace")
				return
			}
			if ok && first == '[' {
				problem(w, http.StatusBadRequest, "JSON-RPC batches are not supported; send one message per request")
				return
			}
			r.Body = struct {
				io.Reader
				io.Closer
			}{br, r.Body}
		}
		sdk.ServeHTTP(w, r.WithContext(withRemoteAddr(r.Context(), r.RemoteAddr)))
	})
	if o.DisableCrossOriginProtection {
		return inner
	}
	cop := http.NewCrossOriginProtection()
	for _, origin := range o.TrustedOrigins {
		_ = cop.AddTrustedOrigin(origin) // documented: an invalid origin is ignored
	}
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusForbidden, "cross-origin browser requests are not allowed")
	}))
	return cop.Handler(inner)
}

// assumedProtocolVersion is the version the MCP specification tells a
// server to assume when a request has no Mcp-Protocol-Version header.
const assumedProtocolVersion = "2025-03-26"

// isInitialize reports whether r is a POST of the initialize request, the
// one request that legitimately has no Mcp-Protocol-Version header. It
// reads at most limit bytes (4 MiB when zero) of the body and puts them
// back.
func isInitialize(r *http.Request, limit int64) bool {
	if r.Method != http.MethodPost || r.Body == nil {
		return false
	}
	if limit <= 0 {
		limit = 4 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	if err != nil || int64(len(body)) > limit {
		return false
	}
	var m struct {
		Method string `json:"method"`
	}
	return json.Unmarshal(body, &m) == nil && m.Method == "initialize"
}

// protocolAtLeast reports whether version v, a YYYY-MM-DD date as MCP
// versions are, is not older than floor. A malformed v is not.
func protocolAtLeast(v, floor string) bool {
	if _, err := time.Parse(time.DateOnly, v); err != nil {
		return false
	}
	return v >= floor
}

// challengeOf builds the WWW-Authenticate value.
func challengeOf(o HandlerOptions) string {
	realm := o.Realm
	if realm == "" {
		realm = "mcp"
	}
	c := "Bearer realm=" + quoted(realm)
	if o.ResourceMetadata != "" {
		c += ", resource_metadata=" + quoted(o.ResourceMetadata)
	}
	if len(o.Scopes) > 0 {
		c += ", scope=" + quoted(strings.Join(o.Scopes, " "))
	}
	return c
}

// quoted returns s as an RFC 9110 quoted-string: backslash and double quote
// are escaped as quoted-pairs, other text, non-ASCII included, is kept, and
// control characters (which could split the header) are dropped.
func quoted(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// problem writes an RFC 9457 problem details answer.
func problem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "about:blank", "title": http.StatusText(status), "status": status, "detail": detail,
	})
}

// maxLeadingSpace bounds the whitespace firstNonSpace skips, so a client
// cannot stream it endlessly before the SDK's body limit applies.
const maxLeadingSpace = 4096

// firstNonSpace returns the first byte of br that is not JSON whitespace,
// leaving it unread. It reports false when there is none within
// maxLeadingSpace bytes or reading fails; the SDK then sees the same
// failure. The skipped whitespace stays buffered in br, so br.Buffered()
// reaching maxLeadingSpace tells too much of it from a read failure.
func firstNonSpace(br *bufio.Reader) (byte, bool) {
	for i := range maxLeadingSpace {
		b, err := br.Peek(i + 1)
		if err != nil {
			return 0, false
		}
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return b[i], true
	}
	return 0, false
}

// ObserveCalls returns SDK middleware that tells o about every tools/call
// the server handles, for servers whose tools [New] did not build (typed
// SDK tools): add it with srv.AddReceivingMiddleware. The [CallInfo] has
// no Class and no Status; Outcome is [OutcomeOK], or [OutcomeError] for
// a tool error result or, with Err set, a protocol error (such as an
// unknown tool). now times the call; nil means time.Now.
func ObserveCalls(o Observer, now func() time.Time) mcp.Middleware {
	if now == nil {
		now = time.Now
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok || method != "tools/call" {
				return next(ctx, method, req)
			}
			start := now()
			res, err := next(ctx, method, req)
			info := CallInfo{Outcome: OutcomeOK, Err: err}
			if call.Params != nil {
				info.Tool = call.Params.Name
			}
			if r, ok := res.(*mcp.CallToolResult); err != nil || ok && r.IsError {
				info.Outcome = OutcomeError
			}
			info.Duration = now().Sub(start)
			o(ctx, info)
			return res, err
		}
	}
}
