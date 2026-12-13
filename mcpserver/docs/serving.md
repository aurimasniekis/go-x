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
`/mcp` request reach it, and its `RemoteAddr` is the MCP client's. Add a
channel marker or anything else with `WithRequestHook`:

```go
mcpserver.InProcess(apiHandler,
    mcpserver.WithPathPrefix("/api/v1"),
    mcpserver.WithRequestHook(func(r *http.Request, call mcpserver.Request) {
        r.Header.Set("X-Via", "mcp")
        r.Header.Set("X-MCP-Tool", call.Tool)
    }))
```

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
  `TrustedOrigins`. Agents are not browsers and send neither.
- **Body limit.** `MaxRequestBytes` (default 4 MiB) answers 413 beyond it.
- **No DNS-rebinding check.** The SDK's check refuses a loopback connection
  with another Host, which is every request through a reverse proxy. The
  credential check and the cross-origin refusal cover what it protects.

Refusals are RFC 9457 problem details (`application/problem+json`).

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
