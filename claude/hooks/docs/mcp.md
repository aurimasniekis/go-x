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

## Which session is calling

The ctx passed to `NewMCPSession`, and to every `HandleMCP` call, carries
the name of the registered session (the argument of `Server.Register`) that
opened the connection. Read it with `hooks.SessionFromContext(ctx)`, for
example to answer a tool call for *this* session:

```go
func (f *factory) NewMCPSession(ctx context.Context, send hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
    session, _ := hooks.SessionFromContext(ctx)
    return &handler{session: session}, nil
}
```

The value is set by the server after the token is checked, so a client cannot
choose it. Every registered session can still open every `OnMCP` name: the
factory decides what a given session may do (and can return an error from
`NewMCPSession` to refuse it). mcpbridge needs no change; its handlers can
call `SessionFromContext` on the ctx they are given.

## Any stdio MCP client

The relay is harness-neutral. `RelayMCP` only copies newline-delimited
JSON-RPC between its stdin/stdout and the socket; it does not look at the
client's identity, so a Codex `mcp_servers` entry, an editor or a script can
run `binary args... mcp <name>` exactly as Claude Code does. A test drives
it with raw `initialize` and `tools/list` lines. The only Claude-named parts
are the default environment variables (`CLAUDE_HOOKS_ADDR`,
`CLAUDE_HOOKS_TOKEN`) that `EnvFromOS` reads; pass any other client the same
variables, or build an `Env` yourself. `Registration.Settings` itself emits
Claude Code configuration only.

Messages on a connection are handled in arrival order (requests other than
`initialize` may overlap, up to 32 at once), and the handler's ctx ends as
soon as the relay disconnects or the session is unregistered.

Each connection (one per Claude process that starts the relay) gets its own
handler from `NewMCPSession`. The `send` function delivers notifications
such as progress or list changes. A handler error becomes a JSON-RPC
internal error for requests and is dropped for notifications. When the
connection ends, the handler is closed if it implements `io.Closer`.
