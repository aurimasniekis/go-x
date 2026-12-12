---
title: Errors, shutdown and CLI versions
weight: 80
summary: "Tell apart the ways a run can fail, control how claude is stopped, check the CLI version and capabilities, and use the experimental options safely."
---

## Telling failures apart

Every error this package returns wraps a sentinel or is a type you can
branch on with `errors.Is` and `errors.As`. A typical handler for a
one-shot run:

```go
res, err := client.Run(ctx, prompt, headless.WithMaxTurns(20), headless.WithMaxBudgetUSD(2))
switch {
case err == nil:
    return res.Result, nil

case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
    return "", err // we stopped it

case errors.Is(err, headless.ErrInvalidOption):
    return "", err // a bug in our options: nothing was started

case errors.Is(err, headless.ErrNotFound):
    return "", fmt.Errorf("claude is not installed on the target: %w", err)
}

if re, ok := errors.AsType[*headless.ResultError](err); ok {
    // claude ran and gave up: res is set, with cost and session ID.
    switch {
    case res.RateLimited():
        return "", fmt.Errorf("rate limited, retry later: %w", err)
    case re.Subtype == headless.ResultErrorMaxTurns, re.Subtype == headless.ResultErrorMaxBudgetUSD:
        return "", fmt.Errorf("limit reached after $%.2f: %w", res.TotalCostUSD, err)
    }
    return "", err
}
if ee, ok := errors.AsType[*headless.ExitError](err); ok {
    // claude itself failed; Stderr holds the end of its standard error.
    log.Printf("claude exited with %d: %s", ee.Code, ee.Stderr)
}
return "", err
```

### Before anything starts

| Error | Cause |
| ----- | ----- |
| `ErrInvalidOption` | A malformed or conflicting option: `WithSessionID` that is not a UUID, `WithMaxTurns(0)`, an invalid `WithJSONSchema`, `WithPermissionHandler` with `WithPermissionPromptTool`, `WithConfigFS` with `WithConfigDir`, `WithContinue` with `WithResume`, ... |
| `ErrNotFound` | There is no claude on the target (`WithBinary`, the target's `PATH`) |
| `*VersionError` | The CLI is older than `WithMinVersion` asks |
| `ErrNoTarget` | Only from `Client.Command`: an upload with an empty target |
| upload errors | `WithConfigFS` or `WithFiles` could not copy, for example because the target exists |

### While claude runs

| Error | Cause | Session |
| ----- | ----- | ------- |
| `*ResultError` | The last result is an error: a limit (`error_max_turns`, `error_max_budget_usd`), `error_during_execution`, structured output retries, or an API failure (`Subtype` `success` with `APIErrorStatus`) | Run and Ask return the `*Result` too |
| `*ExitError` | claude exited unsuccessfully without an error result that explains why | Code, Signal and the last 8 KiB of standard error |
| `ErrUnsupportedFlag` | claude rejected a flag ("unknown option"): the CLI is older than an option needs | Matched through `*ExitError` |
| `ErrResumeFailed` | `WithResume` did not continue the requested conversation | See [Resuming and forking](resume.md) |
| `ErrNoResult` | The output ended without a result, for example because claude was killed | One-shot runs, and `Turn`/`Ask` when a session ends mid-turn |
| `*DecodeError` | A line looked like JSON but did not parse; a message was lost | Ends the session |
| `ErrLineTooLong` | A line was longer than `WithMaxLineSize` (16 MiB by default) | Ends the session |
| `ErrSlowConsumer` | More messages waited than `WithMessageBuffer` allows | Ends the session |
| `*ControlError` | claude answered a control request with an error | The session goes on |
| `ErrClosed` | A send or control request after `CloseInput` or the end of the session | |

An `*ExitError` matches the sentinel that explains it: `ErrNotFound` for
exit status 127, `ErrUnsupportedFlag` when standard error reports an
unknown option, and `ErrResumeFailed` when it reports no conversation to
resume. Its `Error` text ends with the last line of standard error, which
is usually the CLI's own explanation. To see all of standard error as it
arrives, for logs, use `WithStderr`:

```go
headless.WithStderr(func(line string) { log.Printf("claude: %s", line) })
```

The function runs on the goroutine that copies standard error, so it
must return quickly. `WithDebug` and `WithDebugFile` turn on the CLI's
own debug output, and `WithLogger` makes this package log what it does
(command lines without environment values, control requests) at debug
level.

A `*Result` with `IsError` set can have `Subtype` `success`: the turn
ended because the API failed. `APIErrorStatus` holds the HTTP status and
`RateLimited()` reports a 429. While a run retries, `*APIRetry` messages
show each attempt, and `*RateLimitEvent` messages report the account's
rate-limit state; an `*AssistantMessage` with `Error` set
(`"rate_limit"`, `"authentication_failed"`, `"billing_error"`, ...)
explains a failed request.

## How claude is stopped

When `ctx` ends during `Run` or `Query`, or a `Query` loop breaks early,
claude is stopped in steps, waiting up to the shutdown grace period
before each one:

1. an **interrupt** control request, when a turn is running, so claude
   ends the turn cleanly (skipped with `WithNoInterrupt`);
2. the **end of its input**, after which claude exits once idle;
3. **SIGTERM** to claude's process group;
4. **SIGKILL** to the process group.

`Session.Close` does the same without the interrupt. Signals reach the
whole process group, also over SSH and in containers, so tools claude
started stop with it. No call returns before the process and all its
goroutines are gone, and uploads are removed after that.

`WithShutdownGrace(d)` sets the grace period (5 seconds by default). It
also bounds how long output may stay open after claude exits, for
example when a background process inherited it. Shorter is better in
tests and when you would rather lose a turn's last words than wait;
longer gives claude time to finish writing files after an interrupt.

`WithNoInterrupt` skips step 1. Claude gets SIGTERM after its input is
closed and the grace period has passed, and the open turn produces no
result.

The error after cancellation is `ctx`'s error, wrapped, so check it with
`errors.Is(err, context.Canceled)`. An exit caused by these steps is not
reported as an `*ExitError`.

## CLI versions

The package needs Claude Code `MinimumVersion` (2.1.259) or later and is
tested against `TestedVersion`. Nothing checks the version unless you ask:

```go
minimum, err := headless.ParseVersion(headless.MinimumVersion)
if err != nil {
    return err
}
client := headless.New(headless.WithMinVersion(minimum))

res, err := client.Run(ctx, prompt)
if ve, ok := errors.AsType[*headless.VersionError](err); ok {
    return fmt.Errorf("upgrade claude on the target: have %s, need %s", ve.Have, ve.Need)
}
```

With `WithMinVersion`, `Run`, `Query` and `Start` run `claude --version`
once per Client, host and binary and cache the answer; a CLI updated
under a long-lived Client is not noticed. `Client.Version` returns the
version directly, and `ParseVersion` accepts `claude --version` output,
a leading `v` and pre-release suffixes. `Version.Compare` orders
versions.

An old CLI usually fails on a flag it does not know: an `*ExitError`
matching `ErrUnsupportedFlag`. The README of this module lists the CLI
version each option needs.

### Capabilities

For protocol features, prefer the capabilities that the CLI announces in
its init message over version numbers:

```go
if init := s.Init(); init != nil && init.Has("interrupt_receipt_v1") {
    // Interrupt answers with a receipt of what was queued and canceled.
}
```

`SystemInit.CLIVersion` and `SystemInit.Version()` give the version of
the CLI that actually runs, also when you did not ask for a check.

## Experimental options

Options and methods whose doc comment starts with "Experimental:" use
flags or control requests that the official SDKs send but the CLI does
not document. They work with the tested CLI version, and may change or
disappear with any CLI release:

| Option or method | Does |
| ---------------- | ---- |
| `WithThinking(ThinkingAdaptive)`, `WithThinking(ThinkingDisabled)` | Adaptive thinking on, or thinking off (`--thinking`) |
| `WithMaxThinkingTokens(n)` | Thinking budget in tokens |
| `WithThinkingDisplay("summarized")` | How thinking is shown |
| `WithTaskBudget(n)` | A total token budget for the task |
| `WithResumeSessionAt`, `WithResumeDropsTurn`, `WithAwaitInitialize` | Resume details; see [Resuming and forking](resume.md#experimental-resume-options) |
| `Session.SetMaxThinkingTokens(ctx, n)` | Change the thinking budget mid-session; `n <= 0` returns to the default |
| `Session.ApplyFlagSettings(ctx, settings)` | Apply settings as if passed with `--settings`; a key set to null clears it |
| `Session.SetMCPServers(ctx, servers)` | Replace the MCP servers added at run time |
| `Session.ReloadPlugins(ctx)` | Reload plugins |

Use them behind your own feature switch, and expect `ErrUnsupportedFlag`
(for flags) or a `*ControlError` (for requests) from a CLI that dropped
them. For flags this package has no option for at all, `WithArgs`
appends arguments verbatim after every flag it builds, and
`Session.Control` sends any control request.

## See also

- [Examples](examples.md): `ExitError`, `ResultError`, `Client.Version`,
  `ParseVersion`.
- [errors.go](../errors.go) and [version.go](../version.go).
