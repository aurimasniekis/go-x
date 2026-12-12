---
title: What the in-process channel carries
weight: 20
summary: "Which MCP messages travel between Claude Code and a bridged server, which are dropped or refused, and why."
---

claude/headless serves an in-process MCP server over Claude Code's control
protocol. The CLI sends each message for the server as an `mcp_message`
control request, and the host's answer carries the server's response. The
host can also send an `mcp_message` to the CLI, which acknowledges it with
an empty success and no MCP response. mcpbridge maps the SDK server's
connection onto these two directions.

## From the client to the server

| Message | What the bridge does |
| ------- | -------------------- |
| Request (`initialize`, `tools/list`, `tools/call`, ...) | Passes it to the server and returns the response with the same ID |
| Notification (`notifications/initialized`, `notifications/cancelled`, ...) | Passes it to the server and returns no response |
| Response | Drops it: the bridge sends the client no requests |
| Not JSON | Answers with a JSON-RPC error, code -32700 |
| Not JSON-RPC 2.0, or an invalid ID | Answers with a JSON-RPC error, code -32600 |
| Request whose ID is still pending | Answers with a JSON-RPC error, code -32600, without passing it on |

Requests run concurrently, as the SDK runs them; `initialize` and
notifications are handled in the order they arrive.

When the context of a `HandleMCP` call ends before the response (headless
cancels it when the CLI withdraws the request), the bridge sends the server
`notifications/cancelled` for the request, whose handler then sees its
context canceled, and `HandleMCP` returns the context's error. The request's
ID stays in use until the server answers, and that late answer is dropped.

A second `initialize` on a session starts the connection over, as a client
that reconnects to the server expects: the session connects to the server
afresh and closes the previous connection, whose waiting requests fail
with `ErrClosed`. (The SDK itself refuses a second `initialize` on one
connection.)

## From the server to the client

| Message | What the bridge does |
| ------- | -------------------- |
| Response | Returns it from the `HandleMCP` call that waits for it |
| Notification (logging, progress, list changes, resource updates) | Sends it with the session's `SendFunc`; drops it when there is none or sending fails |
| Request (sampling, elicitation, roots, ping) | Answers it at once with a JSON-RPC error, code -32601 |

Server-to-client requests fail because their answers have no way back: the
CLI acknowledges a host-sent `mcp_message` without an MCP response. So
`ServerSession.CreateMessage`, `Elicit`, `ListRoots` and `Ping` return an
error at once instead of hanging, with a message that says the in-process
channel carries no requests from the server. The SDK's keepalive pings
fail the same way and would close the session, so do not set
`ServerOptions.KeepAlive` on a bridged server.

`Bridge.HandleMCP` serves a default session without a `SendFunc`, so its
notifications are dropped; sessions that headless creates have one.
`WithLogger` logs, at debug level, every message the bridge drops or
refuses.

## Channels

Claude Code channels (servers with the `claude/channel` capability that
push `notifications/claude/channel`) do not work in print mode: `claude -p`
ignores channel notifications however they arrive, so an in-process server
cannot use them through headless.
