# mcpbridge

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/mcpbridge.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/mcpbridge)

Serve an MCP Go SDK server in process, one JSON-RPC message at a time: in-process (sdk) MCP servers for claude/headless.

mcpbridge wraps a server built with the official
[MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) so that a host
can pass it each message of the client and get the answer back, without a
pipe, socket or HTTP listener. Its main host is
[claude/headless](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/headless),
whose in-process ("sdk") MCP servers carry their traffic over Claude Code's
control protocol: the tools run in your Go program even when claude runs
over SSH or in a container.

## Install

```sh
go get github.com/aurimasniekis/go-x/mcpbridge@latest
```

## Usage

Build the server with the SDK, typed tools included, and hand the bridge to
headless:

```go
type lookupIn struct {
    ID int `json:"id" jsonschema:"the ticket number"`
}

type lookupOut struct {
    Title  string `json:"title"`
    Status string `json:"status"`
}

server := mcp.NewServer(&mcp.Implementation{Name: "tickets", Version: "v1"}, nil)
mcp.AddTool(server, &mcp.Tool{Name: "lookup", Description: "Look up a ticket"},
    func(ctx context.Context, req *mcp.CallToolRequest, in lookupIn) (*mcp.CallToolResult, lookupOut, error) {
        t, err := store.Ticket(ctx, in.ID)
        if err != nil {
            return nil, lookupOut{}, err // reported to Claude as a tool error
        }
        return nil, lookupOut{Title: t.Title, Status: t.Status}, nil
    })

res, err := client.Run(ctx, "What is ticket 42 about?",
    headless.WithSDKMCPServer("tickets", mcpbridge.New(server)), // tools appear as mcp__tickets__*
    headless.WithAllowedTools("mcp__tickets"),
)
```

`mcpbridge.New(server)` implements headless's `MCPSessionFactory` without
importing headless: every claude session gets a `Session` of its own, with
its own initialize handshake, closed when the claude session ends. The
server's notifications (logging, progress, tool list changes) reach the CLI;
requests from the server to the client (sampling, elicitation, roots) fail
at once with an error.

Other hosts call `HandleMCP` with raw JSON-RPC:

```go
bridge := mcpbridge.New(server, mcpbridge.WithLogger(logger))
session, err := bridge.NewSession(ctx, sendToClient) // sendToClient may be nil
if err != nil {
    return err
}
defer session.Close()

resp, err := session.HandleMCP(ctx, msg) // nil for notifications
```

`bridge.HandleMCP` serves a single default session, for hosts with one
client.

## Guides

- [Expose Go tools to Claude](docs/exposing-tools.md)
- [What the in-process channel carries](docs/channel.md)
- [Test tools](docs/testing.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
