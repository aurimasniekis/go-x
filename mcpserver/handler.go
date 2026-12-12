package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// HandlerOptions configures [Server.Handler] and [NewHandler]. The zero
// value fails closed: with no Authenticate, every request is refused with
// 401 unless AllowUnauthenticated is set. Every protection is on.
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
	// TrustedOrigins are origins (such as "https://app.example.com") whose
	// browser requests are allowed although they are cross-origin.
	TrustedOrigins []string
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
//     from TrustedOrigins.
//   - JSON-RPC batches (a body starting with '[') are refused with 400: one
//     request would carry many tool calls past a per-call rate limit.
//   - The SDK's DNS-rebinding check is off. It refuses a loopback
//     connection with another Host, which is every request through a
//     reverse proxy; the credential check and the cross-origin refusal
//     cover what it protects against.
//
// Refusals are RFC 9457 problem details (application/problem+json). The
// client address of the request reaches [InProcess] dispatches. The
// handler is safe for concurrent use. An invalid entry in TrustedOrigins
// is ignored.
func NewHandler(srv *mcp.Server, o HandlerOptions) http.Handler {
	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        o.MaxRequestBytes,
	})
	challenge := challengeOf(o)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (o.Authenticate == nil && !o.AllowUnauthenticated) || (o.Authenticate != nil && !o.Authenticate(r)) {
			w.Header().Set("WWW-Authenticate", challenge)
			problem(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if r.Method == http.MethodPost && r.Body != nil {
			br := bufio.NewReader(r.Body)
			if first, ok := firstNonSpace(br); ok && first == '[' {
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
	cop := http.NewCrossOriginProtection()
	for _, origin := range o.TrustedOrigins {
		_ = cop.AddTrustedOrigin(origin) // documented: an invalid origin is ignored
	}
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusForbidden, "cross-origin browser requests are not allowed")
	}))
	return cop.Handler(inner)
}

// challengeOf builds the WWW-Authenticate value.
func challengeOf(o HandlerOptions) string {
	realm := o.Realm
	if realm == "" {
		realm = "mcp"
	}
	c := "Bearer realm=" + strconv.Quote(realm)
	if o.ResourceMetadata != "" {
		c += ", resource_metadata=" + strconv.Quote(o.ResourceMetadata)
	}
	if len(o.Scopes) > 0 {
		c += ", scope=" + strconv.Quote(strings.Join(o.Scopes, " "))
	}
	return c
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

// firstNonSpace returns the first byte of br that is not JSON whitespace,
// leaving it unread. It reports false when there is none or reading fails;
// the SDK then sees the same failure.
func firstNonSpace(br *bufio.Reader) (byte, bool) {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return 0, false
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return b, br.UnreadByte() == nil
	}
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
