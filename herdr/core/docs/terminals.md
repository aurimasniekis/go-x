---
title: Running and driving terminals
weight: 20
summary: "Start programs in terminals, find them again, type into them, wait for their turns, read their screens and end them."
---

A terminal is a program the core runs in a pseudo-terminal that outlives
whoever started it. You address it by its **address** (`t7` on its own
core, `machine/t7` for a terminal on a [machine the core
added](machines.md)) or by its **name**, unique among live terminals.
Every method below that takes a terminal accepts either.

The snippets assume a connected `c *core.Client` (see
[connecting](connecting.md)) and a `ctx`.

## Starting a program: Run

```go
r, err := c.Run(ctx, core.RunRequest{
    Argv:   []string{"go", "test", "./..."},
    Cwd:    "/src/project",
    Name:   "tests",
    Labels: map[string]string{"role": "test", "repo": "project"},
})
if err != nil {
    return err
}
fmt.Println(r.Address, r.PID != nil) // t4 true
```

`Run` returns once the program runs, with the terminal's record
(`RunResult` embeds `Terminal`). Zero fields are left out of the
request, so the core's defaults apply. The fields that matter most:

| Field | What it does |
| ----- | ------------ |
| `Argv` | The program and its arguments, run without a shell. Or a template name followed by its task: see below. |
| `Line` | A shell line, run by the machine's shell instead of `Argv`. With neither, the machine's shell starts. |
| `Name` | 1 to 32 of `a-z 0-9 - _ .`, unique among live terminals (`KindNameTaken` otherwise). |
| `Cwd` | The working directory; default the core's, or the home directory with `On`. |
| `On` | Run on a machine the core added; the address is then `machine/tN`. |
| `Labels` | Free-form `key=value` pairs, for `List`, `Subscribe` and `View` filters. |
| `Env` | Variables added to or overriding the core's environment. **Never secrets**: use `SecretEnv`, see below. |
| `SecretEnv` | Credentials for the program's environment, delivered without being stored: see below. |
| `Size` | The initial grid; nil means the core's headless size (default 200x120). |
| `Remove` | Remove the terminal right after its program exits. |
| `Keep` | Recover the terminal in place with a new shell if its program is lost. |
| `Wait`, `Timeout` | Wait until it is not working, as `Wait` does, and return its output too. |

### Environment is stored in plaintext

The core **persists `RunRequest.Env` in plaintext** in its state
directory, and shows it to anyone who can connect to the core. Do not
pass API keys, tokens or passwords in `Env`: use `SecretEnv`. `Env` can
only add or override variables; to remove one, start the program through
`env -u NAME ...`.

### Secret environment: SecretEnv

```go
r, err := c.Run(ctx, core.RunRequest{
    Argv:      []string{"deploy", "--prod"},
    SecretEnv: map[string]string{"API_TOKEN": token},
})
```

`Run` writes the values to a mode 0600 file in a private folder on the
machine the terminal runs on, using `Exec` (so the values travel as
stdin of a one-off command, not as `Run` parameters), and starts the
program through a shell line that opens the file, deletes it, and only
then loads it and `exec`s `Argv` (or runs `Line`). The file is gone
before the values take effect, so no value can stop the deletion.

What this does and does not promise:

- With herdr-core 0.1.x at its default log level, the values are not in
  the core's state directory, in `List` and `Get` results, in events, or
  in this package's logs. That is the core's behavior: a core that logs
  `Exec` input at a debug level would keep them. It is not verified for
  `On` (remote machines), where the input also passes over the machine
  link.
- `Terminal.Argv` and `RunResult.Argv` show the wrapper line
  (`["sh", "-c", "exec 3<'/tmp/herdr-secret.X/env' ..."]`), not your
  `Argv`. Code that matches the program name in `Argv` must not rely on
  it with `SecretEnv`.
- If `Run` fails, or `ctx` ends after staging, the file is removed. The
  staging step itself ignores the cancellation of `ctx` (it is bounded
  to 30 seconds), so a cancel never leaves a half-made file. If the
  client process dies, or the core is unreachable, between staging and
  start, the file stays in `$TMPDIR` (mode 0600, private folder) until
  the next `SecretEnv` run on that machine removes `herdr-secret.*`
  folders older than an hour.
- If `Run` returns an error after the core already started the terminal
  (a transport error), the cleanup can race the launcher: the program
  may not start, or may start although `Run` reported an error.

- Names must be valid shell variable names and must not also be in
  `Env`. Names that change the shell that loads the file (`PATH`, `IFS`,
  `ENV`, `BASH_ENV`, `SHELL`, `PS4`, `CDPATH`, `PWD`, `UID`, and similar)
  are `ErrInvalid`, as are `Argv` and `Line` together.
- It needs a POSIX shell, `mktemp`, `find` and `rm` on the machine, and the
  core's `Exec`.
- A template name in `Argv` does not work: the line replaces `Argv`.
- The program still has the values: if it prints or logs its
  environment, they appear there. Descendants inherit them.

### Running to completion

With `Wait: true`, `Run` returns when the program stops working (it
exits, or reports a status other than `working`) or when the wait times
out, with the terminal's text in `Output` and how the wait ended in
`Wait`:

```go
r, err := c.Run(ctx, core.RunRequest{
    Argv:    []string{"make", "test"},
    Cwd:     "/src/project",
    Remove:  true, // nothing to clean up afterwards
    Wait:    true,
    Timeout: 10 * time.Minute,
})
if err != nil {
    return err
}
switch {
case r.Wait.ExitCode != nil:
    fmt.Println("exit", *r.Wait.ExitCode)
case !r.Wait.Ended:
    fmt.Println("still running after 10m:", r.Address)
}
fmt.Print(r.Output)
```

A timeout is a check-in, not an error: the program keeps running, and
you can `Wait` on it again. Canceling `ctx` cancels the wait
cooperatively; the program keeps running too. For a program that only
has to produce output and exit, `Exec` (see
[files and commands](files-and-documents.md)) needs no terminal at all.

### Templates

When `Argv[0]` names a template (a `templates/NAME.md` file beside the
core's `config.toml`; see [running cores](running-cores.md)), the
template's command starts, and once the agent is ready the template's
body plus the rest of `Argv` is sent as its first message:

```go
r, err := c.Run(ctx, core.RunRequest{Argv: []string{"reviewer", "Review the diff in /tmp/change.patch"}})
if err != nil {
    return err
}
if fm := r.FirstMessage; fm != nil && !fm.Sent {
    fmt.Println("first message not sent:", fm.Reason)
}
```

`Client.Templates` lists the templates the core can run, with an
`Error` for files it cannot use.

### Parents and children

When the Client has a caller (`WithCaller`, typically a program running
in a terminal itself), the new terminal becomes the caller's child:

- the core types short notes about the child into the parent (its turn
  ended, it blocked, it exited) unless `NoNotify` is set, or `notes` is
  off in the config;
- the child is ended when its parent's program ends, unless
  `OutliveParent` is set;
- `Wait` with `Children` waits on the children (below).

`Parent` names another parent explicitly; `NoParent` starts a
top-level terminal even when the Client has a caller.

## Finding terminals

```go
l, err := c.List(ctx, core.ListRequest{Labels: map[string]string{"role": "test"}})
if err != nil {
    return err
}
for _, t := range l.Terminals {
    fmt.Println(t.Address, t.Name, t.State, t.Status)
}
fmt.Println(l.HiddenFinished, "finished terminals not shown")
```

`List` returns live terminals here and on the machines the core added,
followed by the lines to those machines (`Machines`). Set `All` to
include finished terminals. A machine that does not answer within a few
seconds is left out rather than waited on; check `Machines` for its
state.

`Get` returns one terminal, live or finished, or a `*core.Error` of
kind `KindNotFound`:

```go
t, err := c.Get(ctx, "tests")
if core.KindOf(err) == core.KindNotFound {
    // gone: removed, or never existed
}
```

A `Terminal` carries the program (`Argv`, `Cwd`, `PID`), its lifecycle
(`State`, `Reason`, `ExitCode`, `Signal`; `Live()`, `Created()`,
`Finished()`), its grid, its `Title`, what runs in it now
(`Foreground`), and its self-reported status (`Status`, `Records`,
`Turn`; see [status reports](status-reports.md)). To follow terminals
as they change instead of polling, use
[events and a View](streams-and-events.md).

## Typing: Send, Keys, Interrupt

`Send` pastes text and presses Enter, the way a person would. It is
polite: if a person is typing in the terminal, it waits until their
draft is sent or cleared (at most 60 seconds after their last key);
otherwise it waits for about 3 seconds of quiet output first.

```go
s, err := c.Send(ctx, core.SendRequest{
    Terminal: "review",
    Text:     "Now check the error handling",
    If:       core.StatusIdle, // only if it is not already working
})
switch core.KindOf(err) {
case "":
case core.KindStatusMismatch:
    return errors.New("agent is busy")
case core.KindBlocked:
    return errors.New("agent waits for an answer: read its screen first")
default:
    return err
}
fmt.Println("sent at turn", s.Turn)
```

- A program that is **blocked** (for example on a permission dialog)
  refuses the send with `KindBlocked`; `Force: true` types anyway, and
  the text may answer the dialog.
- `If` types only when the status is exactly `StatusIdle` or
  `StatusWorking`, else `KindStatusMismatch`.
- `SendResult.Started` reports whether the program went working within
  a few seconds; it is nil for programs that do not report status.
- `Wait: true` then waits for the turn the send started and returns it
  in `SendResult.Wait`.
- Canceling `ctx` cancels the send cooperatively: text already being
  typed is finished.

`Keys` presses named keys (`"enter"`, `"esc"`, `"tab"`, `"up"`,
`"ctrl+c"`, `"alt+x"`, `"f5"`, single characters), encoded for the
program's current keyboard mode, after the same quiet period. An empty
list fails with `ErrInvalid` before anything is sent.

`Interrupt` presses the program's stop key (`esc` for programs that
report status, `ctrl+c` otherwise) and reports what it observed within
the timeout (default 10s): `OutcomeStopped`, `OutcomeExited`,
`OutcomeStillWorking` or `OutcomeUnknown`. It never escalates; `Kill`
does.

## Waiting: Wait

`Wait` returns when the program is not working: it reports any status
but `working`, exits, or is lost. It is a **check-in**: when its timeout
passes (default the core's `wait_timeout`, 180s), it returns with
`Ended` false and the current status, not an error. Loop on it rather
than setting a long context deadline, because canceling the context
aborts the wait:

```go
for {
    w, err := c.Wait(ctx, core.WaitRequest{Terminal: "review", Timeout: 5 * time.Minute})
    if err != nil {
        return err
    }
    if w.Ended {
        fmt.Println(w.Reason, w.Status) // e.g. status done, or exit
        break
    }
    // Still working: report progress, check a budget, then wait again.
}
```

`WaitResult.Reason` says what ended it: `WaitStatus`, `WaitExit` (with
`ExitCode` or `Signal`), `WaitOutput`, `WaitTimeout`, `WaitNotStarted`,
`WaitChildren` or `WaitMessage` (a message to the caller arrived;
`From` is its sender).

- For programs that do not report status, set `Output`: the wait ends
  when output printed after it started contains that text.
- With `Children: core.ChildrenAll`, it waits until none of the
  terminal's children (by default the caller's) is working;
  `ChildrenAny` returns the parent's unseen news (a child's turn ended,
  it blocked, errored or exited), else waits for the next child to stop.
  `Children` holds one result per child. Without a terminal or a caller
  this fails with `KindNeedsTarget`.

## Reading the screen: Read

```go
s, err := c.Read(ctx, core.ReadRequest{Terminal: "review", Lines: 200})
if err != nil {
    return err
}
if !s.Complete {
    log.Printf("partial read (%s): %s", s.How, s.Why)
}
fmt.Print(s.Text)
```

`Read` works on live and finished terminals and returns the screen plus
`Lines` of history above it as text. `How` is `screen`, `history`, or
`stitched` for a full-screen program read by scrolling it. `Complete`
is false when part of the request may be missing: `Why` is `working`,
`blocked` or `error` for a full-screen program that was not scrolled,
and `gap` or `unaligned` for a stitched read. For the raw byte stream,
with colors and live updates, [attach](streams-and-events.md) instead.

## Ending and cleaning up

| Method | Does |
| ------ | ---- |
| `Kill` | Ends the program: hangup, then terminate, then kill. Returns the terminal as observed after. |
| `Remove` | Removes a finished terminal; a live one fails with `KindLive` (kill it first). |
| `Keep` | Sets whether a live terminal is recovered with a new shell after its program is lost. Streams end on loss; attach again after the `restarted` event. |
| `Label` | Sets labels; an empty value removes that label. |

```go
if _, err := c.Kill(ctx, "tests"); err != nil && core.KindOf(err) != core.KindNotFound {
    return err
}
if err := c.Remove(ctx, "tests"); err != nil && core.KindOf(err) != core.KindNotFound {
    return err
}
```

Finished terminals stay listable (with `All`) and readable until
removed; `RunRequest.Remove` removes them automatically on exit.

Each method's doc comment lists the error kinds it can return; see
[errors and cancellation](errors.md) for handling them, and the
[examples](examples.md) for runnable versions of `Send`, `Wait`, `Read`
and `Keys`.
