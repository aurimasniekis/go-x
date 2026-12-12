---
title: Test tools
weight: 30
summary: "Test a bridged MCP server with raw JSON-RPC, with the SDK's in-memory client, or end to end with headlesstest."
---

A bridged server needs no claude, network or model to test. Pick the level
that matches what you check.

## Raw JSON-RPC through the bridge

Drive a `Session` with the messages the CLI sends. This checks what Claude
Code sees, byte for byte:

```go
func TestLookup(t *testing.T) {
    s, err := mcpbridge.New(newServer(fakeStore())).NewSession(t.Context(), nil)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()

    for _, msg := range []string{
        `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"v1"}}}`,
        `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
    } {
        if _, err := s.HandleMCP(t.Context(), json.RawMessage(msg)); err != nil {
            t.Fatal(err)
        }
    }
    resp, err := s.HandleMCP(t.Context(), json.RawMessage(
        `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup","arguments":{"id":42}}}`))
    if err != nil {
        t.Fatal(err)
    }
    if !strings.Contains(string(resp), `"title":"Broken login"`) {
        t.Errorf("lookup = %s", resp)
    }
}
```

Pass a `SendFunc` that records its messages to check notifications, and a
`WithLogger` handler to see what the bridge drops.

## The SDK's in-memory client

To test the tools rather than the wire format, connect an `mcp.Client` to
the same server with `mcp.NewInMemoryTransports` and call
`ClientSession.CallTool`; this needs no bridge. Connect the server first:

```go
serverT, clientT := mcp.NewInMemoryTransports()
ss, err := server.Connect(ctx, serverT, nil)
if err != nil {
    t.Fatal(err)
}
defer ss.Close()
cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v1"}, nil).Connect(ctx, clientT, nil)
if err != nil {
    t.Fatal(err)
}
defer cs.Close()
res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "lookup", Arguments: map[string]any{"id": 42}})
```

## End to end with headlesstest

claude/headless's `headlesstest` package is a scripted fake claude. Its
`Request` step sends an `mcp_message` to your program, and
`Expect("control_response")` reads the answer, so a test can check that a
run wires the server in:

```go
fake, err := headlesstest.New(headlesstest.Script{
    headlesstest.Handshake(), headlesstest.Expect("user"),
    headlesstest.Request(`{"subtype":"mcp_message","server_name":"tickets","message":{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude","version":"v1"}}}}`),
    headlesstest.Expect("control_response"),
    headlesstest.Emit(headlesstest.Result("done")),
    headlesstest.WaitEOF(),
})
```

`Fake.Calls` returns what the fake read, including the server's answers.
A notification the server sends during the run arrives at the fake as a
`control_request` with subtype `mcp_message`: script it with
`Expect("control_request:mcp_message")` followed by `Respond("{}")`.
