---
title: Files, commands and documents
weight: 40
summary: "Hand files to a terminal with Put, run commands with Exec, read and edit files through the core, and share small JSON documents safely."
---

Besides terminals, the core moves files, runs one-off commands and keeps
small shared JSON documents. All of it works on this machine and, with
`On` (or a `machine/tN` address), on any [machine the core
added](machines.md), so your program needs one connection rather than a
transport per machine.

The snippets assume a connected `c *core.Client` and a `ctx`.

## Giving a terminal a file: Put

`Put` writes a file beside a **live** terminal, on that terminal's
machine, in a folder the core removes together with the terminal. It
returns where the file landed, as the terminal's machine sees it, and
types nothing: tell the program yourself.

```go
p, err := c.Put(ctx, core.PutRequest{Terminal: "review", Name: "screenshot.png", Data: png})
if err != nil {
    return err
}
_, err = c.Send(ctx, core.SendRequest{Terminal: "review", Text: "The failing page is in " + p.Path})
```

- `Name` keeps its extension (`.png` stays `.png`); when the name is
  taken the core adds a suffix, so always use the returned `Path`.
- `Data` is at most `MaxPutBytes` (8 MiB); more fails with `ErrInvalid`
  before anything is sent.
- Above 1 MiB, for a terminal on this core, and when the core offers
  `put_chunks`, the data goes in 1 MiB pieces; a failed or canceled
  transfer is aborted on the core. Otherwise one request carries it.
- A finished terminal fails with `KindFinished`. Canceling `ctx` aborts
  the put.

## Running a command: Exec

`Exec` runs one program to completion **without a terminal** and returns
its exit and exactly what it wrote. Use it for quick, non-interactive
work (checking a tool, building, `git status`); use a terminal for
anything long-running, interactive, or that a person or agent should be
able to watch.

```go
r, err := c.Exec(ctx, core.ExecRequest{
    Argv:    []string{"git", "status", "--porcelain"},
    Cwd:     "/src/project",
    On:      "build-1", // empty: this machine
    Timeout: 30 * time.Second,
})
if err != nil {
    return err // the core could not run it at all
}
switch {
case r.TimedOut:
    return fmt.Errorf("git status timed out after %s", r.Elapsed)
case r.Code == nil:
    return fmt.Errorf("git status killed by signal %d", *r.Signal)
case *r.Code != 0:
    return fmt.Errorf("git status: exit %d: %s", *r.Code, r.Stderr)
}
dirty := len(r.Stdout) > 0
```

A nonzero exit or a timeout is a **result, not an error**: check
`Code`, `Signal` and `TimedOut`. Errors mean the core could not run the
program (`KindSpawnFailed`, `KindMachineUnknown`, ...).

| Field | Notes |
| ----- | ----- |
| `Argv` / `Line` | `Argv` runs without a shell; `Line` is run by the machine's shell. |
| `Env` | Set on top of the core's environment. |
| `Input` | Standard input, at most `MaxExecInput` (8 MiB); nil closes stdin. |
| `Timeout` | Ends the program and everything it started; zero means the core's default (60s), at most 600s. |

`Stdout` keeps the first 8 MiB and `Stderr` the first 1 MiB;
`Truncated` reports that more was written. Canceling `ctx` ends the
program and everything it started.

## Reading and editing files

`ReadFile`, `WriteFile` and `EditFile` work on text files here or on an
added machine. A `FileRequest` names the file: `Path` is absolute, or
relative to `Cwd` (default the core's directory, or the home directory
with `On`).

```go
f := core.FileRequest{Path: "go.mod", Cwd: "/src/project", On: "build-1"}

r, err := c.ReadFile(ctx, f, 1, 5) // lines 1 to 5
if err != nil {
    return err
}
fmt.Printf("lines %d-%d of %d:\n%s", r.First, r.Last, r.Lines, r.Text)

_, err = c.EditFile(ctx, f, core.Edit{Old: "go 1.26.0", New: "go 1.27.0"})
if core.KindOf(err) == core.KindEditFailed {
    // Old was not found exactly once: the file changed under you.
}
```

- `ReadFile(ctx, f, offset, limit)`: from line `offset` (counted from
  1; zero also means the first line), at most `limit` lines (zero means
  all), up to
  `MaxFileBytes` (8 MiB). Line ends are kept. `Last` below `First`
  means no lines. A binary file fails with `KindNotText`.
- `WriteFile` replaces the file whole, making missing folders. An
  existing file keeps its mode and a symbolic link is followed. **A new
  file gets the core's default mode**: for a file that must be private,
  create it with `hostexec.Host.WriteFile` (which takes a mode) or
  `chmod` it with `Exec` before writing secrets into it. Over 8 MiB
  fails with `ErrInvalid`.
- `EditFile` replaces each `Edit.Old`, which must occur **exactly once**
  in the file as it was, with `New`. Edits must not overlap, and all are
  made or none (`KindEditFailed`). It is written like `WriteFile`. Small
  exact edits are safer than read-modify-write of a whole file another
  program may be changing.

## Shared documents

Documents are small named JSON values (at most `MaxDocBytes`, 1 MiB)
that the core persists and versions. They suit state that several
programs or agents share: a task board, a lock, progress counters.
Document names follow the terminal name rules.

`GetDoc(ctx, name, on)` returns the value and its version; a name never
written returns JSON `null` and version 0. `SetDoc` writes only if the
version you give still matches, and returns the new version. On a
mismatch it fails with `KindConflict`: read again and retry.

```go
func addTask(ctx context.Context, c *core.Client, task string) error {
    for {
        d, err := c.GetDoc(ctx, "tasks", "")
        if err != nil {
            return err
        }
        var tasks []string
        if err := json.Unmarshal(d.Value, &tasks); err != nil { // null gives nil
            return err
        }
        value, err := json.Marshal(append(tasks, task))
        if err != nil {
            return err
        }
        _, err = c.SetDoc(ctx, core.SetDocRequest{Name: "tasks", Value: value, Version: d.Version})
        if core.KindOf(err) == core.KindConflict {
            continue // someone else wrote first
        }
        return err
    }
}
```

- A nil `Value` or JSON `null` deletes the value but keeps the version,
  so a writer holding the old version still conflicts.
- A value that is not JSON or over 1 MiB fails with `ErrInvalid` before
  sending.
- Every successful write emits a `doc` event with the name and new
  version (not the value). Subscribe with `Docs: []string{"tasks"}` (or
  a prefix such as `"build-*"`) to hear them, then `GetDoc`; see
  [events](streams-and-events.md). Subscribe before the first `GetDoc`
  so no change slips between them.
- `On` reads and writes the documents of an added machine; doc events
  from it carry the machine's name in `Event.Machine`.

Runnable versions: the [`Put`, `Exec`, `EditFile` and `SetDoc`
examples](examples.md).
