# mcpserver

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/mcpserver.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/mcpserver)

Serve an application's own HTTP API as MCP tools with the official Go SDK: tools from OpenAPI or a registry, in-process or remote dispatch, a hardened streamable HTTP handler and stdio.

mcpserver turns API operations into
[MCP](https://modelcontextprotocol.io) tools for AI agents. A tool call is
validated against the tool's JSON Schema, mapped to an HTTP request and run
through your application's own `http.Handler` with the caller's
credentials, so authentication, authorization, validation, idempotency and
audit stay the API's: an agent can never do what the HTTP API would refuse,
and there is no second copy of the rules to keep in sync.

## Install

```sh
go get github.com/aurimasniekis/go-x/mcpserver@latest
```

## Usage

Mark the operations to offer in your OpenAPI document with the
`x-mcp-class` extension (`read`, `write` or `destructive`), and
optionally `x-mcp-tool` (the tool name; the default is the operationId in
snake_case) and `x-mcp-permission` (or your own extension, with
`WithPermissionExtension`):

```json
"/items/{id}": {
  "delete": {
    "operationId": "deleteItem",
    "summary": "Delete an item",
    "x-mcp-class": "destructive",
    "x-mcp-permission": "items:delete",
    "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}]
  }
}
```

Then derive the tools, run them through the API handler and serve them next
to the API:

```go
tools, err := mcpserver.FromOpenAPI(openAPIJSON)
if err != nil {
    return err
}
srv, err := mcpserver.New(&mcp.Implementation{Name: "app", Version: version}, tools,
    mcpserver.InProcess(apiHandler, mcpserver.WithPathPrefix("/api/v1")),
    mcpserver.WithInstructions("Items are ... Read tools are safe; confirm before deleting."),
    mcpserver.WithLimiter(limiter, nil),          // per token; go-x ratelimit fits
    mcpserver.WithObserver(auditAndCount),        // tool, class, outcome, status, duration
)
if err != nil {
    return err
}
mux.Handle("/mcp", srv.Handler(mcpserver.HandlerOptions{
    Authenticate:     hasValidToken,              // required: nil is 401 unless AllowUnauthenticated
    ResourceMetadata: "https://app.example.com/.well-known/oauth-protected-resource",
}))
```

The caller's `Authorization` header travels with every call, so the API
checks the token as for any request. Without OpenAPI, write the `[]Tool`
registry by hand: name, class, method, path, parameters and, optionally, a
JSON Schema.

A JSON request body is one `body` argument by default. Pass
`mcpserver.WithFlatBodies()` to `FromOpenAPI` to offer an object body's
properties as top-level arguments instead (`{"title":"x"}`, not
`{"body":{"title":"x"}}`); operations whose body is not a plain object, or
whose property names clash with a parameter, keep `body`.

In process, your handler receives the tool call's context, so it can tell
who is calling and that the call came through MCP:
see "Mark and identify MCP calls" in
[Serve over HTTP and stdio](docs/serving.md).
If your API wants `If-Match` on changes, `WithDefaultIfMatch("*")` sends it
for write tools when the model leaves it out.

What you get:

- **Tool definitions** with `readOnlyHint`, `destructiveHint`,
  `idempotentHint` and `openWorldHint`, a `[read-only]`,
  `[changes data]` or `[DESTRUCTIVE ...]` tag and the required
  permission in the description, and `_meta` entries for both.
- **Results** that are the API's JSON body as structured content, and tool
  errors `{"error":{"code","message","status","details"}}` read from RFC
  9457 problem details or `{"error":{...}}` bodies. `ShapeEnvelope`
  returns `{status, etag, location, request_id, body, truncated}`
  instead.
- **A hardened endpoint**: stateless JSON streamable HTTP, JSON-RPC batches
  refused, cross-origin browser requests refused (bearer-only endpoints can
  [turn that off](docs/serving.md)), a request body limit, and the SDK's
  DNS-rebinding check off so it works behind a reverse proxy.
- **Clean shutdown** under a go-x `httpserver.Group`: open
  `subscriptions/listen` requests end when it drains, running tool calls
  finish.
- **stdio**: `srv.ServeStdio(ctx)` with a `Remote` dispatcher that calls
  the running API.
- **Governance**: open tool classes (`ClassSensitiveRead`, `ClassExcluded`,
  custom ones), a per-principal `WithToolFilter` and
  `WithPermissionFilter` for list and call, an
  `Approver` hook for tools marked `ApprovalRequired`, and a
  `MinProtocolVersion` floor on the endpoint.
- **A tool reference**: `srv.Markdown()`, to commit and test against.

Servers with typed SDK tools that do not go through an HTTP API can still
use the endpoint and the observation hook:
`mcpserver.NewHandler(sdkServer, opts)` and
`sdkServer.AddReceivingMiddleware(mcpserver.ObserveCalls(observe, nil))`.

To give the same tools to an in-process Claude Code session, hand
`srv.MCP()` to
[mcpbridge](https://pkg.go.dev/github.com/aurimasniekis/go-x/mcpbridge).

## Guides

- [Offer an API as MCP tools](docs/api-tools.md)
- [Serve over HTTP and stdio](docs/serving.md)
- [Results, errors and observation](docs/results.md)
- [Control who sees and calls which tool](docs/governance.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
