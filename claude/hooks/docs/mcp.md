---
title: In-process MCP over the relay
weight: 30
summary: "Serve an MCP server from the supervising process to an interactive session: the factory shape, per-connection state and server-initiated messages."
---

`Server.OnMCP(name, factory)` serves an MCP server from your process. The
generated settings declare it as a stdio server that runs
`binary args... mcp <name>`; `RelayMCP` copies newline-delimited JSON-RPC
between Claude and the server's connection. Claude sees the tools as
`mcp__<name>__<tool>`.

`MCPSessionFactory` has the same shape as the one in
[claude/headless](../../headless), so a bridge from
[mcpbridge](../../../mcpbridge) satisfies it without an adapter:

```go
srv.OnMCP("tools", mcpbridge.New(mcpServer))
```

Messages on a connection are handled in arrival order (requests other than
`initialize` may overlap, up to 32 at once), and the handler's ctx ends as
soon as the relay disconnects or the session is unregistered.

Each connection (one per Claude process that starts the relay) gets its own
handler from `NewMCPSession`. The `send` function delivers notifications
such as progress or list changes. A handler error becomes a JSON-RPC
internal error for requests and is dropped for notifications. When the
connection ends, the handler is closed if it implements `io.Closer`.
