---
title: Expose Go tools to Claude
weight: 10
summary: "Serve typed MCP tools from your Go program to Claude Code through claude/headless, with a session per claude run."
---

An in-process MCP server is a set of tools that lives in your Go program
and that Claude Code calls like any other MCP server. The CLI never starts
a process or opens a socket for it: each JSON-RPC message travels over the
control protocol on claude's standard input and output, so the tools run
next to your data even when claude runs over SSH or in a container.

## Build the server

Write the server with the official MCP Go SDK. `mcp.AddTool` infers the
input and output JSON schemas from Go types; `json` tags name the fields,
`jsonschema` tags describe them, and fields without `omitempty` are
required.

```go
type lookupIn struct {
    ID int `json:"id" jsonschema:"the ticket number"`
}

type lookupOut struct {
    Title  string `json:"title"`
    Status string `json:"status"`
}

func newServer(store *Store) *mcp.Server {
    server := mcp.NewServer(&mcp.Implementation{Name: "tickets", Version: "v1"}, nil)
    mcp.AddTool(server, &mcp.Tool{Name: "lookup", Description: "Look up a ticket by number"},
        func(ctx context.Context, req *mcp.CallToolRequest, in lookupIn) (*mcp.CallToolResult, lookupOut, error) {
            t, err := store.Ticket(ctx, in.ID)
            if err != nil {
                return nil, lookupOut{}, err
            }
            return nil, lookupOut{Title: t.Title, Status: t.Status}, nil
        })
    return server
}
```

An error returned by a typed tool handler reaches Claude as a tool result
with `isError` set and the error's text, so the model can react to it.
Invalid arguments are refused the same way before the handler runs.

## Hand it to headless

```go
client := headless.New(headless.WithHost(host))
res, err := client.Run(ctx, "Summarise ticket 42",
    headless.WithSDKMCPServer("tickets", mcpbridge.New(newServer(store))),
    headless.WithAllowedTools("mcp__tickets"),
)
```

- The tools appear to Claude as `mcp__<server>__<tool>`:
  `mcp__tickets__lookup`.
- In print mode a tool needs permission like any other: allow the server's
  tools with `WithAllowedTools("mcp__tickets")`, or answer prompts with
  `WithPermissionHandler`.
- Give the option to `headless.New` to serve the tools in every run of the
  Client, or to one call to serve them in that run only.

## One session per claude run

`mcpbridge.New` returns a `Bridge`, which implements headless's
`MCPSessionFactory`. A headless `Session` (one `Run`, `Query` or `Start`)
calls `Bridge.NewMCPSession` on its first message for the server and gets a
`mcpbridge.Session` of its own: its own initialize handshake, log level and
subscriptions, so concurrent runs of one Client never share MCP state. When
the claude session ends, headless closes it: running tool handlers see
their context canceled, and the close waits for them to return.

One `mcp.Server` serves every session, so keep per-run state out of the
server itself. Tool handlers learn which session called them from
`req.Session`, an `*mcp.ServerSession`.

## Contexts

A tool handler's context is canceled when Claude withdraws the call (an
interrupt, a timeout) or the claude session ends. It carries the values of
the context of the message that opened the session, not those of later
messages; pass request-scoped data through tool arguments instead.

## Notify the CLI

The server's notifications reach the CLI through the function that
headless passes to `NewMCPSession`. Changing the tool set at run time
works: `server.AddTool` or `server.RemoveTools` makes the SDK send
`notifications/tools/list_changed` to every session, and the CLI lists the
tools again. Logging (`ServerSession.Log`, after the client set a level)
and progress (`ServerSession.NotifyProgress`) travel the same way. See
[What the in-process channel carries](channel.md) for what does not.
