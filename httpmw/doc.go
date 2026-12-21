// Package httpmw is the standard middleware chain for net/http servers:
// request IDs, the client address behind trusted proxies, panic recovery,
// security headers with a per-request CSP nonce, cache control, request body
// limits, slow-client progress guards and access logs. It uses only the standard library and go-x/ulid.
//
// Every middleware has the shape func(http.Handler) http.Handler, so it
// works with http.ServeMux and any router; [Chain] composes them, outermost
// first:
//
//	handler := httpmw.Chain(
//		httpmw.RequestID(httpmw.RequestIDConfig{}),
//		httpmw.Resolver{Trusted: proxies}.Middleware,
//		httpmw.SecurityHeaders(httpmw.SecurityConfig{HSTS: true}),
//		httpmw.NoStore("/api/"),
//		httpmw.AccessLog(httpmw.AccessLogConfig{Logger: logger}),
//		httpmw.Recover(logger, nil),
//		httpmw.LimitBody(1<<20, nil),
//	)(mux)
//
// # Entry points
//
//   - [RequestID] gives every request an ID (a ULID by default), stored in
//     the context ([RequestIDFrom]) and echoed in X-Request-ID.
//   - [Resolver] finds the client address: the TCP peer, or the right-most
//     X-Forwarded-For entry not added by a trusted proxy, or
//     CF-Connecting-IP behind Cloudflare. [Resolver.Middleware] stores it in
//     the context ([ClientIPFrom]); [ParsePrefixes] reads proxy networks
//     from configuration.
//   - [Recover] turns a panic into a 500 and an error log record.
//   - [SecurityHeaders] sets Content-Security-Policy ([DefaultCSP]) with a
//     fresh nonce ([Nonce]), nosniff, frame denial, referrer, cross-origin
//     and permissions policies, and optionally HSTS.
//   - [NoStore] sets Cache-Control: no-store on chosen paths.
//   - [LimitBody] caps request bodies; [LimitBodyFunc] chooses the cap per
//     request, for a larger upload route inside one chain.
//   - [WriteProgress] and [ReadProgress] cut off clients that stop reading
//     the response or stop sending the request body, by giving every write
//     and every body read an idle deadline: slow clients that keep moving
//     are unaffected. [WriteProgress] also replaces the server's WriteTimeout, and releases
//     hijacked connections; [WithWriteWebSocketPaths] exempts chosen routes;
//     a response written without reading the body is marked Connection: close
//     by [ReadProgress]. See [WithWriteIdle], [WithWriteChunk],
//     [WithReadIdle] and [WithBodyBound].
//   - [AccessLog] logs one record per request with slog and passes a
//     [Record] to a hook for metrics.
//   - [StatusWriter] records the status and size of a response; it keeps
//     Flush, Hijack, ReadFrom and [http.ResponseController] working.
//
// Errors the middleware itself answers (a panic, an oversize body) are
// written by an [ErrorFunc]; the default, [Problem], writes an RFC 9457
// application/problem+json document.
//
// Same-origin checks for unsafe requests and safe post-login redirects are
// in go-x/auth/session (SameOrigin, SafeRedirect); rate-limit keys that group
// IPv6 clients by /64 are in go-x/ratelimit (IPKey).
//
// # Zero values and concurrency
//
// The configuration structs are ready to use as zero values, with the
// defaults documented on each field; the zero [Resolver] trusts no proxy.
// Every returned middleware is safe for concurrent use, provided the
// callbacks it is given are. A [StatusWriter], like any ResponseWriter,
// belongs to one request.
package httpmw
