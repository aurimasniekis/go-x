---
title: One-shot runs
weight: 10
summary: "Send one prompt with Run or Query: read the messages as they arrive, the result, its cost and usage, structured output and streamed text."
---

A one-shot run starts claude, sends one prompt and reads its output until
claude exits. `Client.Run` returns only the final result; `Client.Query`
yields every message on the way. Both start a new process for each call,
so a run costs one process start and nothing is shared between calls
unless you resume a session (see [Resuming and forking](resume.md)).

## Which one to use

| You want | Use |
| -------- | --- |
| The answer, its cost and its session ID | `Run` |
| Progress: tool calls, text as it is written, retries | `Query` |
| Several prompts in one process, or control requests while it runs | `Start` (see [Sessions](sessions.md)) |

The zero `Client` runs `claude` from this machine's `PATH`. `New` sets
options for every call, and each call adds its own after them; when two
options set the same thing, the later one wins, and list options such as
`WithAllowedTools` accumulate:

```go
client := headless.New(
    headless.WithModel("sonnet"),
    headless.WithMaxBudgetUSD(1),
)

// This call runs with haiku and the $1 budget.
res, err := client.Run(ctx, "Summarize CHANGELOG.md", headless.WithModel("haiku"))
```

A `Client` is safe for concurrent use: run as many calls in parallel as
you like, each with its own process.

## Run

`Run` returns the last `*Result` of the run. Read the answer from
`Result`, and keep `SessionID` if you may want to continue the
conversation later:

```go
res, err := client.Run(ctx, "List the exported functions of parser.go",
    headless.WithAllowedTools("Read", "Grep"),
    headless.WithMaxTurns(5),
)
if err != nil {
    return err
}
fmt.Println(res.Result)
fmt.Printf("%d turns, %.1fs, $%.4f, session %s\n",
    res.NumTurns, float64(res.DurationMS)/1000, res.TotalCostUSD, res.SessionID)
```

When the result is an error (it hit `WithMaxTurns`, `WithMaxBudgetUSD`, or
the API failed), `Run` returns **both** the `*Result` and a
`*ResultError`, so you still see the cost and session ID of a failed run.
When claude itself fails, `Run` returns an `*ExitError` together with the
last result it saw, if any. [Errors, shutdown and CLI versions](errors.md)
lists every case.

## Query

`Query` returns an iterator of `(Message, error)` pairs. The process
starts when the loop starts, not when `Query` is called. Switch on the
concrete types you care about and ignore the rest:

```go
for m, err := range client.Query(ctx, "Fix the failing test in ./parser") {
    if err != nil {
        return err // the last pair of a failed run
    }
    switch m := m.(type) {
    case *headless.SystemInit:
        log.Printf("session %s, model %s, tools %v", m.SessionID, m.Model, m.Tools)
    case *headless.AssistantMessage:
        for _, use := range m.ToolUses() {
            log.Printf("tool %s %s", use.Name, use.Input)
        }
        if text := m.Text(); text != "" {
            log.Print(text)
        }
    case *headless.UserMessage:
        // Tool results that the CLI sends back to the model.
    case *headless.APIRetry:
        log.Printf("API error %d, retry %d of %d", m.ErrorStatus, m.Attempt, m.MaxRetries)
    case *headless.Result:
        log.Printf("done: $%.4f", m.TotalCostUSD)
    }
}
```

Every line claude writes decodes to a `Message`:

| Type | What it is |
| ---- | ---------- |
| `*SystemInit` | Opens every turn: session ID, model, tools, MCP servers, CLI version and capabilities |
| `*AssistantMessage` | A message from the model; `ParentToolUseID` is set for a subagent's |
| `*UserMessage` | Tool results going back to the model, or replayed prompts (`WithReplayUserMessages`) |
| `*Result` | Ends a turn |
| `*StreamEvent` | A raw API streaming event, with `WithPartialMessages` |
| `*APIRetry`, `*RateLimitEvent` | A failed API request that will be retried, the account's rate limits |
| `*PermissionDenied` | A tool call that permissions refused |
| `*TaskEvent` | A background task (a subagent or shell) started, progressed, finished or changed |
| `*HookLifecycle` | A hook started, progressed or finished, with `WithHookEvents` |
| `*CompactBoundary`, `*ConversationReset`, `*SessionStateChanged`, `*PromptSuggestion` | Compaction, a cleared conversation, idle or running, a predicted next prompt |
| `*System` | A system message with a subtype this package does not know |
| `*Unknown` | A message of a type this package does not know |

New CLI versions add message types and fields. They never break decoding:
unknown types arrive as `*Unknown` (or `*System`), and every message keeps
the exact line it came from in `Raw()`, so you can decode fields this
package does not know yourself:

```go
case *headless.Unknown:
    var v struct {
        Detail string `json:"detail"`
    }
    if json.Unmarshal(m.Raw(), &v) == nil {
        log.Printf("%s: %s", m.Kind, v.Detail)
    }
```

Content blocks work the same way. `AssistantMessage.Content` and
`UserMessage.Content` hold value types (`TextBlock`, `ThinkingBlock`,
`ToolUseBlock`, `ToolResultBlock`, `ServerToolUseBlock`, ...), with
`UnknownBlock` for the rest:

```go
for _, b := range m.Content {
    switch b := b.(type) {
    case headless.ThinkingBlock:
        log.Print("thinking: ", b.Thinking)
    case headless.ToolUseBlock:
        log.Printf("call %s (%s)", b.Name, b.ID)
    }
}
```

### Stopping early

Breaking out of the loop, or cancelling `ctx`, stops claude gracefully:
an interrupt request for the running turn, then the end of its input,
then SIGTERM, then SIGKILL, waiting the shutdown grace period
(`WithShutdownGrace`, 5 seconds by default) before each step. The loop
returns only after the process and all its goroutines are gone, so a
`break` can take up to a few grace periods when claude does not react.

```go
ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
defer cancel()
for m, err := range client.Query(ctx, prompt) {
    if errors.Is(err, context.DeadlineExceeded) {
        return fmt.Errorf("claude took too long: %w", err)
    }
    // ...
}
```

### When the run ends

A result ends a **turn**, not necessarily the run. Without callbacks,
`Query` closes claude's input after the first result and claude exits
once it is done. With callbacks (`WithPermissionHandler`, `WithHook`,
`WithSDKMCPServer`), input stays open until claude reports the session
idle, so that background tasks that finish after the result can still
ask for permission or run hooks. Such a task can start another turn: keep
reading until the loop ends rather than stopping at the first `*Result`.
`Run` already does this and returns the last result.

## Cost and usage

A `*Result` carries the totals of the run:

- `TotalCostUSD`: the cost in dollars, as the CLI computes it.
- `Usage`: input, output and cache tokens of the run.
- `ModelUsage`: the same per model, with `CostUSD`, `WebSearchRequests`
  and the context window, keyed by model name. Subagents and fallback
  models show up here.
- `DurationMS` and `DurationAPIMS`: wall time and time spent in the API.
- `NumTurns`: agentic turns, the unit `WithMaxTurns` limits.
- `PermissionDenials`: tool calls that were refused.

Each `*AssistantMessage` has its own `Usage` for one API request, useful
for live accounting. Bound unattended runs with `WithMaxTurns` and
`WithMaxBudgetUSD`; either ends the run with an error result
(`error_max_turns`, `error_max_budget_usd`) rather than an exit error.

## Structured output

`WithJSONSchema` makes the final answer conform to a JSON Schema. The
matching JSON is in `Result.StructuredOutput`; `Result.Result` may be
empty:

```go
type review struct {
    Verdict string   `json:"verdict"`
    Issues  []string `json:"issues"`
}

schema := json.RawMessage(`{
    "type": "object",
    "properties": {
        "verdict": {"enum": ["approve", "request_changes"]},
        "issues": {"type": "array", "items": {"type": "string"}}
    },
    "required": ["verdict", "issues"]
}`)
res, err := client.Run(ctx, "Review the diff in HEAD", headless.WithJSONSchema(schema))
if err != nil {
    return err
}
var r review
if err := json.Unmarshal(res.StructuredOutput, &r); err != nil {
    return err
}
```

A schema that is not valid JSON is reported as `ErrInvalidOption` before
anything starts. When the model cannot produce matching output, the run
ends with an `error_max_structured_output_retries` result.

## Streaming text

`WithPartialMessages` adds a `*StreamEvent` for every API streaming event.
`TextDelta` returns the text of text deltas, which is enough to print the
answer as it is written; the complete `*AssistantMessage` still follows:

```go
for m, err := range client.Query(ctx, prompt, headless.WithPartialMessages()) {
    if err != nil {
        return err
    }
    if e, ok := m.(*headless.StreamEvent); ok {
        if text, ok := e.TextDelta(); ok {
            fmt.Print(text)
        }
    }
}
```

For other events (tool input deltas, thinking deltas), decode `Event`
yourself. Events of subagents have `ParentToolUseID` set.

## Inspecting the command line

`Client.Command` returns the program, arguments, environment and
directory a call would use, without running anything. It is handy in logs
and tests, and for starting claude some other way, for example in a
terminal multiplexer. `Command.String` leaves out the environment, which
can hold secrets:

```go
cmd, err := client.Command(headless.WithModel("haiku"), headless.WithMaxTurns(3))
if err != nil {
    return err // ErrInvalidOption, or ErrNoTarget for an upload without a target
}
log.Print(cmd) // claude -p --output-format stream-json ... --model=haiku --max-turns=3
```

Agents (`WithAgents`), hooks and other callbacks travel in the initialize
request on standard input, so they are not part of the command line.

## See also

- [Sessions](sessions.md) for several prompts in one process.
- [Errors, shutdown and CLI versions](errors.md).
- [Examples](examples.md): `Client.Query`, `WithJSONSchema`,
  `WithPartialMessages`, `ResultError`.
- [message.go](../message.go) for every message type and field.
