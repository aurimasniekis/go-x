---
title: Permissions, hooks and MCP servers
weight: 30
summary: "Answer permission prompts, run hooks and serve MCP tools from Go functions in your own process while claude works."
---

Three kinds of callbacks run in your process while claude works, over the
control protocol on claude's standard input and output:

| Option | Called when | Typical use |
| ------ | ----------- | ----------- |
| `WithPermissionHandler` | A tool call would ask for permission | Policy in Go: allow, deny, rewrite the input |
| `WithHook` | A hook event fires (PreToolUse, Stop, ...) | Audit, block or annotate actions |
| `WithSDKMCPServer` | Claude talks to an MCP server you serve | Give Claude tools backed by your program |

They work the same with `Run`, `Query` and `Start`, locally and on remote
hosts: the callback always runs here, even when claude runs over SSH or in
a container.

## How callbacks run

- Each request runs in **its own goroutine**, so callbacks may block (ask
  a person, call an API) without stalling the session, and several can run
  at once. Protect shared state.
- The callback's `ctx` is canceled when claude withdraws the request (for
  example because the turn was interrupted) or the session ends. The
  answer is then dropped; return promptly.
- A returned `error` is sent to claude as the request's failure, and
  claude carries on. For a clear answer to a permission prompt, return
  `Deny` with a message instead of an error.
- With callbacks, a one-shot run keeps claude's input open until claude
  reports the session idle, so background tasks that finish after the
  result can still be answered (see [One-shot runs](queries.md)).
- Callbacks are answered only while the input is open: after
  `Session.CloseInput` they can no longer be answered.

## Permission prompts

In print mode nobody can answer a permission prompt, so a tool call that
needs one is refused. `WithPermissionHandler` answers those prompts in Go
instead (`--permission-prompt-tool stdio`):

```go
policy := func(ctx context.Context, r headless.PermissionRequest) (headless.PermissionDecision, error) {
    switch r.ToolName {
    case "Read", "Grep", "Glob":
        return headless.Allow(nil), nil
    case "Bash":
        var in struct {
            Command string `json:"command"`
        }
        if err := json.Unmarshal(r.Input, &in); err != nil {
            return headless.PermissionDecision{}, err
        }
        if strings.HasPrefix(in.Command, "go ") {
            return headless.Allow(nil), nil
        }
        return headless.Deny("Only go commands may run here.", false), nil
    }
    return headless.Deny("", false), nil
}

res, err := client.Run(ctx, "Make the tests pass", headless.WithPermissionHandler(policy))
```

What a decision can do:

- `Allow(nil)` runs the call as requested.
- `Allow(updatedInput)` runs it with different input, for example a
  command with a safer flag or a path rewritten into a sandbox. The input
  must be the tool's full input object.
- `Allow(nil, r.Suggestions...)` also applies the rule changes the CLI
  proposed ("always allow this command"). `PermissionUpdate.Destination`
  defaults to `"session"`: the rule lasts for this session only. Use
  `"localSettings"`, `"projectSettings"` or `"userSettings"` to persist it.
- `Deny(message, false)` refuses the call. Claude sees the message and
  usually tries something else; an empty message is replaced by one naming
  the tool, because the API rejects empty ones.
- `Deny(message, true)` refuses the call and stops the turn.

The request tells you what is being asked: `ToolName`, `Input` (the
tool's input as JSON), `ToolUseID`, `BlockedPath` for file access outside
the allowed directories, `DecisionReason`, the prompt texts `Title`,
`DisplayName` and `Description`, and `AgentID` when a subagent made the
call. `Raw` holds the whole request.

### What reaches the handler

Rules decide first: `WithAllowedTools`, `WithDisallowedTools`, settings
files and the permission mode. The handler sees only calls that would
otherwise prompt. So:

- To see every call, do not pre-allow tools, and keep the mode at
  `PermissionDefault`. `PermissionBypass` and `PermissionDontAsk` mean
  the handler is never asked.
- To get fewer prompts, allow the harmless tools by rule:
  `WithAllowedTools("Read", "Grep", "Glob")`.
- `WithPermissionPrompts(headless.PromptsNone)` denies everything that
  would prompt, without a handler.

`WithPermissionHandler` conflicts with `WithPermissionPromptTool`, which
routes prompts to an MCP tool instead; using both is `ErrInvalidOption`.

To keep a record of refusals without a handler, read
`Result.PermissionDenials` or the `*PermissionDenied` messages.

## Hooks

`WithHook(event, matcher, fn)` runs `fn` when `event` fires. For tool
events the matcher is a tool name pattern such as `"Bash"` or
`"Write|Edit"`; `""` matches everything. Hooks travel in the initialize
request, so they do not touch any settings file, and repeated `WithHook`
calls add more:

```go
audit := func(ctx context.Context, in headless.HookInput) (headless.HookOutput, error) {
    log.Printf("%s %s %s", in.Event, in.ToolName, in.ToolInput)
    return headless.HookOutput{}, nil // carry on unchanged
}

guard := func(ctx context.Context, in headless.HookInput) (headless.HookOutput, error) {
    var file struct {
        Path string `json:"file_path"`
    }
    _ = json.Unmarshal(in.ToolInput, &file)
    if strings.HasSuffix(file.Path, ".env") {
        return headless.HookOutput{
            HookSpecific: json.RawMessage(`{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"secrets are off limits"}`),
        }, nil
    }
    return headless.HookOutput{}, nil
}

res, err := client.Run(ctx, "Tidy up the configuration",
    headless.WithHook(headless.HookPostToolUse, "", audit),
    headless.WithHook(headless.HookPreToolUse, "Write|Edit", guard, headless.HookTimeout(10*time.Second)),
)
```

`HookEvent`, `HookInput` and `HookOutput` are type aliases of the types of
the same names in `github.com/aurimasniekis/go-x/claude/hooks`, so the same
values work with interactive hosts built on that module. `HookInput`
decodes the common fields: `Event`, `SessionID`,
`TranscriptPath`, `CWD`, `PermissionMode`, the tool fields `ToolName`,
`ToolInput`, `ToolResponse` and `ToolUseID`, `Prompt` for
UserPromptSubmit, and `AgentID` and `AgentType` in a subagent. Event
specific fields are in `Raw`.

The zero `HookOutput` lets things continue. Its fields follow the hook
output format of Claude Code:

- `Decision: "block"` with a `Reason` blocks the action and tells Claude
  why (for events that support blocking, such as Stop).
- `Continue` pointing to `false`, with a `StopReason`, stops Claude
  after the hook.
- `SystemMessage` shows a warning; `SuppressOutput` hides the hook's
  output from the transcript.
- `HookSpecific` is the event-specific `hookSpecificOutput` object, such
  as a PreToolUse permission decision or UserPromptSubmit
  `additionalContext`.

`HookTimeout` sets how long claude waits for the hook (60 seconds by
default in the CLI). The `HookEvent` constants list the events this
package knows; any other name is passed through, so newer events work
without an update. `WithHookEvents` additionally streams
`*HookLifecycle` messages as hooks start, progress and finish.

## In-process MCP servers

`WithSDKMCPServer(name, handler)` declares an MCP server of type `sdk` to
claude and routes its JSON-RPC traffic to `handler` over the control
protocol. Claude sees the server's tools as `mcp__<name>__<tool>`, and
`WithAllowedTools("mcp__<name>__*")` allows them without prompts. The
tools run in your process, even when claude runs over SSH or in a
container.

### With the MCP Go SDK

The easiest way to write the server is the official MCP Go SDK with the
sibling module [mcpbridge](/modules/mcpbridge/_index.md): define typed
tools on an `*mcp.Server` and pass the bridge as the handler.

```go
server := mcp.NewServer(&mcp.Implementation{Name: "tickets", Version: "1.0.0"}, nil)
mcp.AddTool(server, &mcp.Tool{Name: "open_tickets", Description: "Lists open tickets for a component."},
    func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
        Component string `json:"component"`
    }) (*mcp.CallToolResult, any, error) {
        text, err := openTickets(ctx, in.Component)
        if err != nil {
            return nil, nil, err
        }
        return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
    })

client := headless.New(
    headless.WithSDKMCPServer("tickets", mcpbridge.New(server)),
    headless.WithAllowedTools("mcp__tickets__*"),
)
```

The bridge implements `MCPSessionFactory`, so every claude session gets
its own MCP connection, and the server's notifications (tool list
changes, progress, logging) reach claude. See the mcpbridge guides for
what the in-process channel carries.

### One handler per session

A plain `MCPHandler` set on a `Client` is shared by every session that
client starts, with nothing telling the sessions apart. A handler that
also implements `MCPSessionFactory` is asked for a fresh
`MCPSessionHandler` on the first message of each session. The factory
gets an `MCPSendFunc` that sends the server's own messages (JSON-RPC
notifications) to claude, and the per-session handler is closed when the
session ends if it is an `io.Closer`. See `ExampleMCPSessionFactory` on
the [Examples](examples.md) page.

### Raw JSON-RPC

Without an MCP library, the handler receives each raw JSON-RPC message
and returns the response, or nil for notifications. It answers
`initialize`, `tools/list` and `tools/call` itself:

```go
tickets := headless.MCPHandlerFunc(func(ctx context.Context, msg json.RawMessage) (json.RawMessage, error) {
    var req struct {
        ID     json.RawMessage `json:"id"`
        Method string          `json:"method"`
        Params struct {
            Name      string          `json:"name"`
            Arguments json.RawMessage `json:"arguments"`
        } `json:"params"`
    }
    if err := json.Unmarshal(msg, &req); err != nil {
        return nil, err
    }
    var result any
    switch req.Method {
    case "initialize":
        result = map[string]any{
            "protocolVersion": "2025-06-18",
            "capabilities":    map[string]any{"tools": map[string]any{}},
            "serverInfo":      map[string]any{"name": "tickets", "version": "1.0.0"},
        }
    case "tools/list":
        result = map[string]any{"tools": []any{map[string]any{
            "name":        "open_tickets",
            "description": "Lists open tickets for a component.",
            "inputSchema": map[string]any{
                "type":       "object",
                "properties": map[string]any{"component": map[string]any{"type": "string"}},
                "required":   []string{"component"},
            },
        }}}
    case "tools/call":
        text, err := lookUpTickets(ctx, req.Params.Arguments)
        if err != nil {
            result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": err.Error()}}}
            break
        }
        result = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
    default:
        if req.ID == nil {
            return nil, nil // a notification needs no answer
        }
        return nil, fmt.Errorf("method %s not supported", req.Method)
    }
    return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
})

res, err := client.Run(ctx, "Which parser tickets are still open?",
    headless.WithSDKMCPServer("tickets", tickets),
    headless.WithAllowedTools("mcp__tickets__*"),
)
```

A returned error is answered with a JSON-RPC error (code -32603) for
you; messages for a server name you did not register get -32601.
`MCPHandler` is an interface, so a type with a `HandleMCP` method works
as well as `MCPHandlerFunc`.

SDK servers are passed in `--mcp-config` together with any
`WithMCPServers` entries, so they survive `WithStrictMCPConfig`. Check
their state in a session with `Session.MCPStatus`.

## See also

- [Examples](examples.md): `WithPermissionHandler`, `WithHook`,
  `WithSDKMCPServer`.
- [Testing with headlesstest](testing.md) to test callbacks with a
  scripted fake.
- [permission.go](../permission.go), [hook.go](../hook.go),
  [mcp.go](../mcp.go).
