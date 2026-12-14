---
title: Sessions
weight: 20
summary: "Keep claude running for many turns with Start: send prompts, read turns, queue and interrupt work, and steer the session with control requests."
---

`Client.Start` starts claude and keeps it running until you close it. A
`*Session` is a conversation of any number of turns in one process, with
the control protocol on top: interrupt a turn, switch the model or the
permission mode, inspect MCP servers and the context window. Use it for
chat-like programs, for agents that take several instructions, and
whenever you need to act on a run while it is going.

## Starting and closing

```go
s, err := client.Start(ctx,
    headless.WithPermissionMode(headless.PermissionAcceptEdits),
    headless.WithAllowedTools("Read", "Grep", "Bash(go test *)"),
)
if err != nil {
    return err
}
defer s.Close()
```

`Start` sends the initialize request (agents, hooks and other callbacks
travel in it) and returns once claude has answered; `s.Initialize()`
holds that answer: slash commands, agents, models and account, as JSON.
`ctx` bounds only the start. The session lives until you close it or
claude exits, so use the `ctx` of each call to bound the work instead.

There are three ways to end a session:

| Method | What it does |
| ------ | ------------ |
| `CloseInput` | Closes claude's input. Claude finishes the work in progress and exits; messages keep arriving until it does. |
| `Close` | Closes the input (up to one grace period if a write is stuck), waits the grace period, then SIGTERM, waits, SIGKILL: up to about three grace periods. Waits for everything and removes uploads. |
| `Wait` | Waits for claude to exit and returns why the session ended. |

`Close` is safe to call more than once and from `defer`; it returns what
`Wait` returns, except that an exit caused by its own signals is not an
error. To let claude finish a turn and exit cleanly, call `CloseInput`
and then read the remaining messages or `Wait`.

## Sending and reading

The simplest loop is `Ask`: send a prompt, wait for its result, discard
everything in between:

```go
res, err := s.Ask(ctx, "Create a Go module named example.com/greet with a Hello function")
if err != nil {
    return err // *ResultError comes with res set, like Run
}
fmt.Println(res.Result)

res, err = s.Ask(ctx, "Now add a table-driven test for Hello")
```

To see the messages of a turn, send with `SendText` (or `Send`) and read
with `Turn`, which stops after the turn's `*Result`:

```go
if _, err := s.SendText(ctx, "Run the tests and fix what fails"); err != nil {
    return err
}
for m, err := range s.Turn(ctx) {
    if err != nil {
        return err // the session ended, or ctx ended
    }
    if a, ok := m.(*headless.AssistantMessage); ok {
        for _, use := range a.ToolUses() {
            log.Printf("%s %s", use.Name, use.Input)
        }
    }
}
```

`Messages` reads every message of every turn until claude exits, which
suits a reader goroutine that feeds a UI while another goroutine sends
prompts:

```go
go func() {
    for m, err := range s.Messages() {
        if err != nil {
            log.Print("session ended: ", err)
            return
        }
        ui <- m
    }
}()
```

The rules that keep this straight:

- **One reader at a time.** `Messages`, `Turn` and `Ask` read the same
  stream. Breaking out of a loop leaves the rest for the next reader;
  nothing is lost or delivered twice.
- **Everything else is concurrent.** `Send`, `SendText`, the control
  methods, `Init`, `SessionID`, `CloseInput`, `Close` and `Wait` can be
  called from any goroutine, also from inside a reading loop.
- **Messages are buffered without limit** by default, so a control
  request never deadlocks behind unread output. If nobody may be reading
  for a long time, cap memory with `WithMessageBuffer(n)`: over the cap
  the session ends with `ErrSlowConsumer`.
- `SessionID()` and `Init()` are empty until the first turn starts:
  claude sends its `*SystemInit` at the start of each turn, not at
  `Start`.

## Prompts with content and priority

`Send` takes a `Prompt`: text, or content blocks such as images and
documents, plus an optional UUID and priority:

```go
png, err := os.ReadFile("screenshot.png")
if err != nil {
    return err
}
id, err := s.Send(ctx, headless.Prompt{
    Content: []headless.ContentBlock{
        headless.TextBlock{Text: "What is wrong with this page?"},
        headless.ImageBlock{Source: headless.Base64Source("image/png", png)},
    },
})
```

`Send` returns the message's UUID (generated when `Prompt.UUID` is
empty); keep it if you may rewind files to this point later.

A prompt sent while a turn is running is queued by claude. `Priority`
says when it is taken up: `PriorityNow` interrupts the running turn,
`PriorityNext` (claude's default) runs after it, and `PriorityLater` runs
when the queue is otherwise empty. How claude groups queued prompts into
turns is up to the CLI, so read results with `Messages` rather than
counting on one `Turn` per prompt when you queue.

## Control requests

Control requests act on the running session and return when claude has
answered. They work while a turn is running, including from inside the
loop that reads it:

```go
// Stop the running turn; with true, also drop prompts queued behind it.
receipt, err := s.Interrupt(ctx, false)

// Switch the model for the next turns; "" returns to the default.
err = s.SetModel(ctx, "opus")

// Let claude edit without asking from now on.
err = s.SetPermissionMode(ctx, headless.PermissionAcceptEdits)

// MCP servers: state, reconnect a failed one, turn one off.
servers, err := s.MCPStatus(ctx)
for _, srv := range servers {
    if srv.Status == "failed" {
        err = s.ReconnectMCPServer(ctx, srv.Name)
    }
}
err = s.ToggleMCPServer(ctx, "browser", false)

// How full the context window is, by category (JSON as the CLI reports it),
// or decoded: categories, tokens in use and the limit, with the JSON in Raw.
usage, err := s.ContextUsage(ctx)
breakdown, err := s.ContextBreakdown(ctx)

// Stop a background task, named by a *TaskEvent's TaskID.
err = s.StopTask(ctx, taskID)
```

After an interrupt the turn still ends with a `*Result`, so keep reading
the turn. CLIs with the `interrupt_receipt_v1` capability (2.1.205 and
later; check `s.Init().Has("interrupt_receipt_v1")`) answer with a
receipt saying what was still queued and what was canceled; older ones
answer with `{}`.

`RewindFiles` restores the files claude changed to their state at a
prompt, named by the UUID `Send` returned. Claude must track file changes
for it, which needs an environment variable at start:

```go
s, err := client.Start(ctx, headless.WithEnv("CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING", "true"))
// ...
id, err := s.SendText(ctx, "Refactor the config loader")
// ... the result was not what we wanted:
err = s.RewindFiles(ctx, id)
```

Every control method returns a `*ControlError` when claude answers with
an error (for example an unknown MCP server name), `ErrClosed` after
`CloseInput` or the end of the session, or the error of `ctx`. If `ctx` ends while the write to claude is blocked
(claude is not reading), the error is `ctx`'s but delivery is unknown: the
line may still arrive later, so do not retry `Send` or a control request
blindly. For a
request without a method, `Control` sends any subtype with a JSON object
payload and returns the answer:

```go
resp, err := s.Control(ctx, "some_new_request", map[string]any{"flag": true})
```

Requests that the official SDKs send but the CLI does not document
(`SetMaxThinkingTokens`, `ApplyFlagSettings`, `SetMCPServers`,
`ReloadPlugins`) are marked experimental; see
[Errors, shutdown and CLI versions](errors.md#experimental-options).

## Per-turn metrics

A long-lived session answers many prompts, and its `Result.TotalCostUSD`
is the cost of the whole session so far. A session sets
`Result.TurnCostUSD` on every result it delivers: the cost of that turn
alone, the difference from the previous result's total. A total that is
lower than the previous one means the CLI already reports a cost per turn,
and then `TurnCostUSD` equals `TotalCostUSD`.

`ReadTurn` reads the running turn like `Turn` and collects what a
caller usually measures: the messages, the result, the text and thinking of
the main conversation, and `TurnStats`:

```go
s, err := client.Start(ctx, headless.WithPartialMessages())
// ...
_, err = s.SendText(ctx, "Summarize the plan")
turn, err := s.ReadTurn(ctx, headless.TurnMatch(func(streamed string) bool {
    return strings.Contains(streamed, "\n\n") // the first paragraph is complete
}))
fmt.Println(turn.Stats.FirstText) // time to the first text delta (needs WithPartialMessages)
fmt.Println(turn.Stats.Match)     // time the predicate first returned true
fmt.Println(turn.Stats.Total)     // time to the result
fmt.Println(turn.Stats.Compacted) // a compact boundary happened in this turn
fmt.Println(turn.Result.TurnCostUSD, turn.Thinking)
```

Times count from the `ReadTurn` call, or from `TurnStart(t)` (take the
time before `Send` to include the write). Only the main conversation counts
for the first text and the predicate, not subagent text. `WithClock` sets
the clock, for tests. On an error result `ReadTurn` returns the collected
turn with a `*ResultError`, like `Ask`.

`AssistantMessage.Thinking()` returns the text of the thinking blocks;
redacted (encrypted) thinking has no text, is skipped, and
`RedactedThinking()` counts it.

## Why a session ended

`Wait` (and `Close`) return nil after a clean exit. Otherwise:

- a `*ResultError` when the last result was an error,
- an `*ExitError` when claude exited unsuccessfully for another reason,
- the error that ended the session: `ErrResumeFailed`, `ErrLineTooLong`,
  `ErrSlowConsumer` or a `*DecodeError`.

`Turn` and `Ask` return the same errors when the session ends in the
middle of a turn, or `ErrNoResult` if it ended cleanly without one.

## See also

- [Permissions, hooks and MCP servers](callbacks.md) for callbacks.
- [Resuming and forking](resume.md) to continue a session in a new process.
- [Examples](examples.md): `Client.Start`, `Session.Turn`,
  `Session.Interrupt`, `Session.MCPStatus`.
- [session.go](../session.go) and [control.go](../control.go).
