---
title: Serve over HTTP and stdio
weight: 20
summary: "Mount the hardened streamable HTTP endpoint, forward credentials, run a stdio server against a remote API, and reuse the endpoint for typed SDK tools."
---

## Streamable HTTP next to the API

```go
srv, err := mcpserver.New(impl, tools, mcpserver.InProcess(apiHandler, mcpserver.WithPathPrefix("/api/v1")))
if err != nil {
    return err
}
mux.Handle("/api/v1/", apiHandler)
mux.Handle("/mcp", srv.Handler(mcpserver.HandlerOptions{
    Authenticate:     hasValidToken,
    ResourceMetadata: "https://app.example.com/.well-known/oauth-protected-resource",
    Scopes:           []string{"items:read", "items:write"},
}))
```

Pass `InProcess` the full API handler, with its middleware, so that
authentication, request limits, logging and audit apply to tool calls as to
any request. The handler runs in the tool call's goroutine with the tool
call's context, so values your middleware puts in the context of the
`/mcp` request reach it, and its `RemoteAddr` is the MCP client's. Add
headers or anything else with `WithRequestHook`:

```go
mcpserver.InProcess(apiHandler,
    mcpserver.WithPathPrefix("/api/v1"),
    mcpserver.WithRequestHook(func(r *http.Request, call mcpserver.Request) {
        r.Header.Set("X-Via", "mcp")
        r.Header.Set("X-MCP-Tool", call.Tool)
    }))
```

## Mark and identify MCP calls

An application that audits changes wants to know that a call came through
MCP, and who made it. With `InProcess` both travel in the request context.

**The channel.** Give the dispatcher a wrapper of your handler. Only tool
calls and resource reads pass through it, so unlike a header, the mark
cannot be set by a client:

```go
viaMCP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    api.ServeHTTP(w, r.WithContext(audit.WithChannel(r.Context(), "mcp")))
})
srv, err := mcpserver.New(impl, tools, mcpserver.InProcess(viaMCP))
```

(`audit.WithChannel` stands for your application's own context value.) The
wrapper is also the place to accept a credential that is only valid for MCP,
such as an OAuth token issued for the `/mcp` resource, or to remove routing
state that the router of `/mcp` left in the context (chi, when both are chi
routers).

**The caller.** The API sees the forwarded `Authorization` header, so the
token or app is identified as on any request. What your middleware around
`/mcp` put in the context, such as the authenticated principal or the SDK's
`auth.TokenInfoFromContext`, reaches the handler too.

**The MCP client's name** is part of the MCP request, not of the HTTP one.
Pass it on from `WithCredentials`, which replaces the default, so keep the
`Authorization` header:

```go
mcpserver.WithCredentials(func(_ context.Context, req *mcp.CallToolRequest) http.Header {
    h := http.Header{}
    if x := req.GetExtra(); x != nil && x.Header != nil {
        h["Authorization"] = x.Header.Values("Authorization")
    }
    if c := req.ClientInfo(); c != nil {
        h.Set("X-Mcp-Client", c.Name)
    }
    return h
})
```

The client names itself, so record the name but never authorize by it. It
may be missing: over the stateless endpoint only clients that send it with
every request (MCP protocol 2026-07-28 and later) have one. Trust the
`X-Mcp-Client` header only when the context carries your MCP mark, because
any HTTP client can send it to the API directly.

What the handler does:

- **Authentication first.** `Authenticate` runs before any MCP processing;
  false answers 401 with `WWW-Authenticate: Bearer realm="mcp",
  resource_metadata="...", scope="..."` (RFC 9728), so OAuth clients find
  your authorization server. The handler fails closed: with a nil
  `Authenticate` every request is 401, unless you set
  `AllowUnauthenticated: true` because your own authentication middleware
  already guards the mount.
- **Stateless JSON.** Every POST stands alone and gets a JSON answer: no
  session outlives a revoked token, no stream to keep open. GET and DELETE
  answer 405.
- **No batches.** A body that starts with `[` is refused with 400: one
  request would otherwise carry many tool calls past a per-call limit.
- **No cross-origin browsers.** Requests with `Sec-Fetch-Site: cross-site`
  or a foreign `Origin` are refused with 403, unless listed in
  `TrustedOrigins`. Agents are not browsers and send neither. A
  bearer-only endpoint can [turn the check off](#turning-the-cross-origin-check-off).
- **Body limit.** `MaxRequestBytes` (default 4 MiB) answers 413 beyond it.
- **No DNS-rebinding check.** The SDK's check refuses a loopback connection
  with another Host, which is every request through a reverse proxy. The
  credential check and the cross-origin refusal cover what it protects (the
  credential check alone when the latter is off).

Refusals are RFC 9457 problem details (`application/problem+json`).

### Turning the cross-origin check off

Some valid clients send an `Origin` that differs from the `Host`: web
applications on other origins, such as hosted assistants, or any browser
client behind a proxy that rewrites `Host`. They get 403. List their origins
in `TrustedOrigins`, or, when you cannot know them, turn the check off:

```go
mux.Handle("/mcp", srv.Handler(mcpserver.HandlerOptions{
    Authenticate:                 hasValidToken, // bearer tokens only
    DisableCrossOriginProtection: true,
}))
```

**Do this only when the endpoint never accepts cookies or other ambient
credentials**: HTTP Basic or Digest authentication, TLS client certificates,
or trust in the client's address or network, whether in `Authenticate` or in
middleware in front of the handler. A browser supplies those by itself on
requests that any web page makes, so without the check a hostile page could
call tools as the user. A bearer token in the `Authorization` header is sent
only by code that holds it, so an endpoint that accepts nothing else loses
nothing. An endpoint open to anyone who reaches it is not safe either: the
page reaches it from the user's network.

## Graceful shutdown

A `subscriptions/listen` request stays open until the client cancels it, so on
its own it would hold up a shutdown until the timeout runs out. Run the server
with a go-x `httpserver.Group`:

```go
var g httpserver.Group
g.Add("app", httpserver.New(mux, httpserver.Config{Addr: ":8080"}))
err := g.Run(ctx)
```

When the group starts to drain, the handler from `Server.Handler` or
`NewHandler` ends open listen requests as completed subscriptions, and leaves
running tool calls to finish. Without a group, nothing changes.

## Credentials

By default each API request carries the `Authorization` header of the MCP
request. Change it with `WithCredentials`, for a cookie-less internal
token, a token exchange, or a fixed token:

```go
mcpserver.WithCredentials(func(ctx context.Context, req *mcp.CallToolRequest) http.Header {
    return http.Header{"Authorization": {"Bearer " + exchange(ctx, req)}}
})
```

The same function supplies the credentials of resource reads. Credentials
always replace a header of the same name that a tool argument set, and tools
cannot take `Authorization`, `Proxy-Authorization`, `Cookie`, `Host`,
`Content-*`, `Transfer-Encoding`, `Connection`, `TE`, `Upgrade`, `Keep-Alive`,
`Proxy-Connection` or `Trailer` as header arguments (names are case-insensitive):
`New` rejects them with `ErrInvalidTool`.

## stdio

A stdio server is started by the MCP client on the user's machine. Let it
call the running API with `Remote` and one token:

```go
auth := http.Header{"Authorization": {"Bearer " + os.Getenv("APP_TOKEN")}}
srv, err := mcpserver.New(impl, tools,
    mcpserver.Remote("https://app.example.com/api/v1", nil),
    mcpserver.WithCredentials(func(context.Context, *mcp.CallToolRequest) http.Header { return auth }))
if err != nil {
    return err
}
return srv.ServeStdio(ctx)
```

`Remote` never follows redirects (a 3xx is returned as the API's answer), so
credential headers cannot leak to another host; point it at the final URL.
It keeps at most 8 MiB of an answer (`WithMaxResponseBytes`), and its
errors never reach the model: the tool result says only that the request
did not complete, and `WithLogger` logs the cause.

## Panics

`InProcess` runs the handler on a goroutine of the MCP SDK, where there is
no `net/http` server to catch a panic. It recovers every panic of the
handler or the request hook, `http.ErrAbortHandler` included (what a
recover middleware raises once the response has started). The tool call
ends with an `unavailable` error, any partial answer is dropped, and
`WithLogger` logs the panic with its stack. A panic in a goroutine that
your handler starts is not covered: recover it there.

## In-process Claude Code sessions

`srv.MCP()` is an ordinary SDK server. Hand it to
[mcpbridge](https://pkg.go.dev/github.com/aurimasniekis/go-x/mcpbridge) to
give the same tools to a claude/headless session in your program:

```go
headless.WithSDKMCPServer("app", mcpbridge.New(srv.MCP()))
```

Over such a bridge there are no HTTP headers, so set `WithCredentials`.

## Typed SDK tools

Servers whose tools call domain code directly, with `mcp.AddTool`, can
still use the endpoint and the observation:

```go
server := mcp.NewServer(impl, nil)
mcp.AddTool(server, &mcp.Tool{Name: "summarize"}, summarize)
server.AddReceivingMiddleware(mcpserver.ObserveCalls(observe, nil))
mux.Handle("/mcp", mcpserver.NewHandler(server, mcpserver.HandlerOptions{Authenticate: hasValidToken}))
```
