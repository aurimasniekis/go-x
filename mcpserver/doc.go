// Package mcpserver offers an application's own HTTP API to AI agents as
// MCP tools, built on the official MCP Go SDK
// (github.com/modelcontextprotocol/go-sdk/mcp), without a second copy of
// the API's rules.
//
// Each tool is one API operation. A tool call is validated against the
// tool's JSON Schema, mapped to the operation's method, path, query,
// headers and body, and run through the application's own [http.Handler]
// (or a remote base URL) with the caller's credentials. Authentication,
// authorization, validation, idempotency and audit are therefore the HTTP
// API's, by construction: a tool can never do what the API would refuse.
//
//	tools, err := mcpserver.FromOpenAPI(openAPIJSON)
//	srv, err := mcpserver.New(&mcp.Implementation{Name: "app", Version: version}, tools,
//		mcpserver.InProcess(apiHandler, mcpserver.WithPathPrefix("/api/v1")))
//	mux.Handle("/mcp", srv.Handler(mcpserver.HandlerOptions{Authenticate: hasToken}))
//
// # Entry points
//
//   - Tools: [FromOpenAPI] derives [Tool]s from an OpenAPI 3.x JSON
//     document, from the x-mcp-class, x-mcp-tool and x-mcp-permission
//     extensions or a [Classifier]; a hand-written []Tool is a registry.
//     [WithPermissionExtension] names another permission extension.
//   - Dispatch: [InProcess] runs the application's handler without a
//     network hop; [Remote] calls a running API (for stdio). Both cap the
//     answer they keep ([WithMaxResponseBytes]). In process, the API handler
//     gets the tool call's context; wrap the handler given to InProcess to
//     mark calls as MCP (see its example).
//   - Server: [New] builds the SDK server, with options for credentials,
//     a [Limiter], an [Observer] (audit and metrics), the result [Shape],
//     error mapping, a default If-Match ([WithDefaultIfMatch]) and read-only
//     [Resource]s. [Server.MCP] returns the SDK
//     server, for any SDK transport or for go-x mcpbridge.
//   - Transports: [Server.Handler] (streamable HTTP) and
//     [Server.ServeStdio]. [NewHandler] and [ObserveCalls] give the same
//     endpoint and observation to servers with typed SDK tools.
//   - Docs: [Server.Markdown] renders the tool reference.
//   - Governance: [Class] is open ([ClassSensitiveRead], [ClassExcluded],
//     [WithClassTraits]); [WithToolFilter] and
//     [WithPermissionFilter] offer each caller its own tools;
//     [WithApprover] gates tools with [Tool].ApprovalRequired; and
//     [HandlerOptions].MinProtocolVersion sets a protocol floor.
//
// # Results
//
// With the default [ShapeBody], a 2xx JSON object answer is the tool's
// structured content and its text. Any other status is a tool error (never
// a protocol error) whose structured content is
// {"error":{"code","message","status","details"}}, read from RFC 9457
// problem details, {"error":{"code","message"}} or {"code","message"}
// bodies. [ShapeEnvelope] returns {"status","etag","location",
// "request_id","body","truncated"} instead.
//
// # Hardening
//
// [Server.Handler] is stateless with plain JSON answers, refuses JSON-RPC
// batches and cross-origin browser requests (unless
// [HandlerOptions].DisableCrossOriginProtection is set, for bearer-only
// endpoints), limits the request body, and
// leaves the SDK's DNS-rebinding check off so it works behind reverse
// proxies. Arguments are validated before dispatch; a path argument is
// always one escaped path segment and never "." or "..", and a header
// argument cannot carry control characters.
//
// # Shutdown
//
// Under an [httpserver.Group], [Server.Handler] and [NewHandler] end open
// subscriptions/listen requests when the group starts to drain, and leave
// running tool calls to finish.
//
// # Concurrency and zero values
//
// A [Server] is immutable after [New] and safe for concurrent use, as are
// the dispatchers and handlers this package returns. The zero Server is not
// usable; [Tool] and [Resource] are plain values that New copies.
package mcpserver
