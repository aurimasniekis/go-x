---
title: Testing with headlesstest
weight: 70
summary: "Test code that uses claude/headless without a real CLI, network or costs: the fake claude, scripts, recorded calls and failure scenarios."
---

The `headlesstest` package is a fake claude program, the `httptest` of
this module. Tests that use it run offline, in milliseconds, with
deterministic output, and they can reproduce what is hard to get from the
real CLI on demand: a permission prompt, a max-turns error, a crash, a
process that ignores SIGTERM.

```go
import "github.com/aurimasniekis/go-x/claude/headless/headlesstest"
```

## Setup

The fake is your test binary itself. `headlesstest.New` writes a script
next to a link named `claude` that points at the test binary, and
`headlesstest.Main`, called first in `TestMain`, turns the process into
the fake when it was started through that link:

```go
func TestMain(m *testing.M) {
    headlesstest.Main()
    os.Exit(m.Run())
}
```

`Main` returns immediately in a normal test run. When it returns it also
sets `GORACE=atexit_sleep_ms=0` (unless `GORACE` already sets it), so
fakes built with `-race` exit without the race detector's one-second
pause.

Then create a fake per test and point a client at it with `WithBinary`:

```go
func TestSummarize(t *testing.T) {
    t.Parallel()
    fake, err := headlesstest.New(headlesstest.Script{headlesstest.Serve()})
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { _ = fake.Close() })

    client := headless.New(
        headless.WithBinary(fake.Path()),
        headless.WithShutdownGrace(200*time.Millisecond), // fast failure paths
    )
    got, err := Summarize(t.Context(), client, "README.md")
    if err != nil {
        t.Fatal(err)
    }
    if got != "echo: Summarize README.md" {
        t.Errorf("Summarize = %q", got)
    }
}
```

Code under test should accept a `*headless.Client` (or options), so
tests can swap the binary. The fake runs on Unix only, like hostexec's
local programs.

## Serve: an echo server

`Serve()` is a complete fake session. It answers every control request
with success (with a default initialize response, and one connected MCP
server named `docs` for `mcp_status`), and each user message with an init
message the first time, an assistant message and a result whose text is
`"echo: "` plus the prompt's text. It works for `Run`, `Query` and
multi-turn sessions, and is enough for most tests of plumbing: options,
prompts, result handling.

## Scripts

For anything else, write the session step by step. A `Script` is a list
of steps that the fake plays in order, from the start, on every run:

| Step | Does |
| ---- | ---- |
| `Handshake()` | Reads the initialize request and answers it. Every Run, Query and Start begins with one. |
| `Expect(what)` | Reads the next input line and checks its type: `"user"`, `"control_request"`, `"control_request:interrupt"`, `"control_response:success"`, ... |
| `Respond(json)`, `RespondError(msg)` | Answers the control request that the last `Expect` read |
| `Request(json)` | Sends a control request to your code (a permission prompt, a hook, an MCP message), with IDs `fake_1`, `fake_2`, ... |
| `Emit(lines...)` | Writes output lines |
| `Stderr(text)` | Writes to standard error |
| `WaitEOF()` | Reads until input ends, answering control requests with success |
| `Exit(code)`, `Hang()`, `IgnoreSIGTERM()`, `Orphan(d)` | Ends the run, blocks until a signal, ignores SIGTERM, leaves a child holding the output open |
| `Version(output)` | Sets what `claude --version` prints, wherever it appears in the script |

`Init`, `Assistant`, `Result` and `ErrorResult` build typical output lines
for session `headlesstest.SessionID`; write other lines by hand as JSON.

A scripted permission prompt, for example, tests a handler end to end:

```go
fake, err := headlesstest.New(headlesstest.Script{
    headlesstest.Handshake(),
    headlesstest.Expect("user"),
    headlesstest.Emit(headlesstest.Init(headlesstest.SessionID)),
    headlesstest.Request(`{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"rm -rf /"},"tool_use_id":"toolu_1"}`),
    headlesstest.Expect("control_response:success"),
    headlesstest.Emit(headlesstest.Result("done")),
    headlesstest.WaitEOF(),
})
```

After the run, `fake.Calls()` shows the answer your handler sent, in the
input lines the fake read (see below).

### When the code does something else

A step that does not get what it expects writes
`headlesstest: expected control_request:set_model, got {...}` to standard
error and exits with status 97. Your code sees an `*headless.ExitError`
with that message in `Stderr`, so a failing test says exactly where the
conversation went off script:

```go
if ee, ok := errors.AsType[*headless.ExitError](err); ok && ee.Code == 97 {
    t.Fatalf("off script: %s", ee.Stderr)
}
```

## Checking what your code sent

Every run of the fake records its arguments, environment, working
directory and the input lines it read. `fake.Calls()` returns them in
the order the runs started:

```go
calls, err := fake.Calls()
if err != nil {
    t.Fatal(err)
}
if len(calls) != 1 {
    t.Fatalf("claude ran %d times", len(calls))
}
c := calls[0]
if !slices.Contains(c.Args, "--max-turns=3") {
    t.Errorf("args = %q", c.Args)
}
if key, _ := c.Getenv("ANTHROPIC_API_KEY"); key != "test-key" {
    t.Errorf("api key = %q", key)
}
if !slices.ContainsFunc(c.Stdin, func(line string) bool {
    return strings.Contains(line, `"behavior":"deny"`)
}) {
    t.Errorf("the handler did not deny: %q", c.Stdin)
}
```

Options produce `--flag=value` arguments (see `Client.Command` for the
exact form), so compare whole arguments. Lines the script never read are
missing from `Stdin`: end scripts with `WaitEOF()` or `Serve()` to record
everything.

To check only the command line, `Client.Command` is simpler than a fake:
it returns the arguments without running anything.

## Failure scenarios

| Scenario | Script | What your code sees |
| -------- | ------ | ------------------- |
| Limit reached | `Emit(Init(...), ErrorResult("error_max_turns", "..."))` | `*ResultError` with `Subtype`, and the `*Result` |
| Old CLI | `Stderr("error: unknown option '--x'\n"), Exit(1)` | `*ExitError` matching `ErrUnsupportedFlag` |
| Version too old | `Version("2.1.100 (Claude Code)")` with `WithMinVersion` | `*VersionError` |
| Crash mid-turn | `Handshake(), Expect("user"), Exit(1)` | `*ExitError`, no result |
| No result | `Handshake(), Expect("user"), Exit(0)` in a one-shot run | `ErrNoResult` |
| Hung CLI | `Handshake(), Expect("user"), IgnoreSIGTERM(), Hang()` and a short ctx | ctx's error after SIGKILL |
| Failed resume | `Serve()` with `WithResume(headless.NewSessionID())` | `ErrResumeFailed` |
| Unreadable output | `Emit("{not json")` | `*DecodeError` |

Use `WithShutdownGrace` with a small value in such tests: every shutdown
step waits up to the grace period, 5 seconds by default.

## Examples in documentation

The [examples](examples.md) of this module run against the fake: that is
how they have a checked `// Output:`. Your own `Example` functions can do
the same, since the package's `TestMain` runs for examples too.

## See also

- [Examples](examples.md): `New`, `Script`, `ErrorResult` in package
  headlesstest.
- [headlesstest.go](../headlesstest/headlesstest.go) and
  [lines.go](../headlesstest/lines.go).
- The module's own tests, such as [client_test.go](../client_test.go),
  use the fake for every scenario above.
