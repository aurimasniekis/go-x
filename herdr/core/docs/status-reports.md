---
title: Status reports from inside a terminal
weight: 60
summary: "Make a program report working, blocked, done or error through OSC 7501 so herdr-core can wait for its turns, and parse such reports."
---

A terminal's output alone does not say whether the program in it is
busy, finished with its turn, or waiting for an answer. Programs that
know tell herdr-core with **OSC 7501 status reports**: escape sequences
written to the terminal, which the core reads from the output and
stores. Coding agents such as Claude Code print them themselves. This
guide is for programs you write that run in a herdr terminal, and for
code that wants to parse the reports.

## What reporting buys you

Once a program reports, the core can:

- end a `Wait` (and `Run` or `Send` with `Wait`) when the program stops
  `working`, instead of on exit or matched output;
- report `SendResult.Started` and count turns (`Terminal.Turn` goes up
  each time the status leaves `working`; `turn` events);
- refuse `Send` while the program is `blocked` (`KindBlocked`), so typed
  text cannot answer a permission dialog by accident;
- interrupt with `esc` rather than `ctrl+c`;
- start a template's first message once the agent is ready, rather than
  after its output goes quiet;
- show the state in `Terminal.Status`, `status` events and every viewer.

## Writing reports

```go
// Before a long step:
core.WriteReport(os.Stdout, core.Report{
    State: core.StatusWorking, App: "migrator", Title: "Migrating", Progress: new(0),
})

// ... work, updating progress now and then:
core.WriteReport(os.Stdout, core.Report{
    State: core.StatusWorking, App: "migrator", Title: "Migrating", Progress: new(60),
})

// Needs a decision:
core.WriteReport(os.Stdout, core.Report{
    State: core.StatusBlocked, Kind: core.BlockedQuestion, App: "migrator",
    Message: "Drop the old table? Type yes or no.",
})

// Turn finished:
core.WriteReport(os.Stdout, core.Report{State: core.StatusDone, App: "migrator", Title: "Migrated"})
```

`WriteReport` writes the whole sequence in one `Write`. Write it to the
**terminal**: standard output when it is the terminal. If your program's
standard output is redirected to a file or pipe, open `/dev/tty` and
write there instead, or the core never sees the report.

| Field | Meaning |
| ----- | ------- |
| `State` | `StatusIdle`, `StatusWorking`, `StatusDone`, `StatusBlocked`, `StatusError`, or `StatusClear` to remove the record. |
| `Kind` | For `blocked`: what it waits for, `BlockedPermission`, `BlockedQuestion` or `BlockedAuth`. |
| `Progress` | 0 to 100, for `working` and `blocked`; nil leaves it out. |
| `App` | The reporting program's name. |
| `Title`, `Message` | A short title and a longer message; any text (they travel base64-encoded). |
| `ID` | A record other than the root one; see below. |

Invalid reports are refused with `ErrInvalid` and nothing is written:
an unknown `State` or `Kind`, a `Progress` outside 0 to 100, or an `ID`
or `App` containing `:`, `;` or a control character. `Report.Append`
appends the sequence to a byte slice and `Report.String` returns it
(empty when invalid), for programs that write to the terminal
themselves.

The sequence is `ESC ] 7501;state=...` with fields in the order
herdr-core writes them, terminated by `ESC \`:

```text
\x1b]7501;state=working:progress=40:app=builder:title=Q29tcGlsaW5n\x1b\\
```

## Records

The **root record** (no `ID`) is the program's own state; it drives the
terminal's status, waits and turns. A program can keep more records by
`ID`, for example one per sub-task or per subagent, which show up in
`Terminal.Records` and in status events but do not change the
terminal's status:

```go
tty := os.Stdout // or /dev/tty, as above
core.WriteReport(tty, core.Report{ID: "tests", State: core.StatusWorking, Title: "Unit tests"})
core.WriteReport(tty, core.Report{ID: "tests/race", State: core.StatusWorking, Title: "Race tests"})
// Later: remove "tests" and everything below it ("tests/...").
core.WriteReport(tty, core.Report{ID: "tests", State: core.StatusClear})
```

Clearing the root record (`StatusClear` without an `ID`) removes the
program's status; `Terminal.Reported` still says that it reported once.

## Reading status from outside

A client sees reports as the terminal's `Status` (the root record, nil
if the program never reported or after it exited), `Records`,
`Reported`, `StatusMS` (when the status word last changed, in ms since
the epoch) and `Turn`, and follows them as `status` and `turn` events:

```go
t, err := c.Get(ctx, "review")
if err != nil {
    return err
}
if s := t.Status; s != nil && s.State == core.StatusBlocked {
    fmt.Printf("%s is blocked (%s): %s\n", t.Address, s.Kind, s.Message)
}
```

## Parsing reports

`ParseReport` parses one report, given the whole sequence (terminated by
`ESC \` or BEL) or its payload from `7501;`. It is as lenient as a
terminal: unknown keys, an unknown kind, a bad progress, and title or
message that are not base64 are ignored. It fails with `ErrInvalid` only
when the input is not a 7501 report, is the `?` query, or has a missing
or unknown state (herdr-core drops those).

```go
r, err := core.ParseReport(seq)
if err != nil {
    return err // not something herdr-core would store
}
fmt.Println(r.State, r.Title)
```

Use it to test that your program reports what you expect, or to watch
reports in output you captured yourself.

## Reporting to the core you run in

A program in a herdr terminal can also call the core, for example to
start helpers as its children. The terminal's environment says where
the core is and who the program is:

```go
socket := os.Getenv("HC_TERMINAL_SOCKET")
c, err := core.DialSocket(ctx, socket, core.WithCaller(core.CallerFromEnv(os.LookupEnv, socket)))
```

With the caller set, terminals it starts become its children, and the
core types notes about them into this terminal (see
[terminals](terminals.md)). Claude Code sessions in herdr terminals are
covered in [Using herdr/core with
claude/settings](/docs/herdr-core-with-claude-settings.md).

Runnable versions: the [`WriteReport` and `ParseReport`
examples](examples.md).
