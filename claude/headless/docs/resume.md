---
title: Resuming and forking
weight: 60
summary: "Continue a conversation in a new claude process: session IDs, WithResume, WithContinue, forks, fixed IDs, and what ErrResumeFailed means."
---

Every run belongs to a session that claude stores on disk, in its
configuration directory. A later run can pick that conversation up in a
new process: after a restart of your program, on a schedule, or to try
two different follow-ups from the same point.

## Getting the session ID

The ID is in every message's `SessionID`, so the result has it, and so
does a failed result:

```go
res, err := client.Run(ctx, "Read the codebase and propose a plan")
if res != nil {
    save(res.SessionID) // also when err is a *ResultError
}
```

In a `Session`, `s.SessionID()` returns it once the first turn has
started.

To know the ID before anything runs, for example to store it alongside a
job record, choose it yourself. `WithSessionID` needs a UUID, and
`NewSessionID` makes one:

```go
id := headless.NewSessionID()
if err := jobs.SetSession(jobID, id); err != nil {
    return err
}
res, err := client.Run(ctx, prompt, headless.WithSessionID(id))
```

A value that is not a UUID is `ErrInvalidOption` before anything starts.
`WithName` gives a session a display name, which `WithResume` also
accepts.

## Resuming

```go
res, err := client.Run(ctx, "Now carry out step one", headless.WithResume(sessionID))
```

`WithResume` takes a session ID, a session name, or the absolute path of
a transcript (`.jsonl`) on the target. The resumed run sees the whole
earlier conversation and adds to it under the same ID. It works the same
with `Query` and `Start`; a session started with `WithResume` keeps going
for as many turns as you send.

`WithContinue` resumes the most recent conversation in the working
directory instead of a named one. It conflicts with `WithResume`
(`ErrInvalidOption`).

## Where sessions live

Claude stores sessions under its configuration directory, per working
directory. A resume therefore needs:

- **the same configuration directory**: `~/.claude` by default, or the
  `WithConfigDir` path. A `WithConfigFS` upload with an empty target is
  temporary and removed when claude exits, and the session with it.
- **the same host**: a session stored on `build.example.com` is not
  visible to a claude in a container.
- **usually the same working directory** (`WithDir`), since sessions are
  grouped by project directory. Resuming by transcript path avoids the
  lookup.

So for resumable remote runs, upload the configuration once to a fixed
path and use `WithConfigDir` afterwards; see
[Running claude remotely](remote.md#keeping-sessions). And do not use
`WithNoSessionPersistence` for runs you may want to resume: it keeps the
session off disk.

## When resuming fails

When `WithResume` names a session ID and claude starts a **different**
session, the run fails with `ErrResumeFailed` instead of silently
answering without the earlier conversation. This package checks two
things:

- claude exits saying it found no such conversation: an `*ExitError`
  whose `Unwrap` returns `ErrResumeFailed`;
- claude's init message reports another session ID: the session is
  stopped and ends with an error wrapping `ErrResumeFailed`.

```go
res, err := client.Run(ctx, prompt, headless.WithResume(id))
if errors.Is(err, headless.ErrResumeFailed) {
    // The configuration directory, host or working directory is not the
    // one the session was stored in, or the session was deleted.
    return startOver(ctx, prompt)
}
```

The ID check applies only to session IDs (UUIDs), not to names or paths,
and not with `WithForkSession`, where a new ID is the point.

## Forking

`WithForkSession` resumes a conversation under a **new** session ID, so
the original stays as it was. Use it to explore alternatives from the
same starting point:

```go
base, err := client.Run(ctx, "Analyze the performance problem in ./cache")
if err != nil {
    return err
}
for _, approach := range []string{"an LRU cache", "a sharded map"} {
    res, err := client.Run(ctx, "Implement the fix using "+approach,
        headless.WithResume(base.SessionID),
        headless.WithForkSession(),
        headless.WithFiles("", workspace), // each fork edits its own copy
    )
    if err != nil {
        return err
    }
    log.Printf("%s: session %s, $%.4f", approach, res.SessionID, res.TotalCostUSD)
}
```

Forking copies the conversation, not the files: forks that edit files in
the same directory see each other's changes. Give each its own workspace,
for example with `WithFiles`.

## Undoing file changes instead

Within a running session, `Session.RewindFiles` restores the files claude
changed to their state at an earlier prompt, without starting a new
process; see [Sessions](sessions.md#control-requests).

## Experimental resume options

The official SDKs pass a few undocumented flags when resuming, available
here as experimental options:

- `WithResumeSessionAt(messageUUID)` resumes only up to the assistant
  message with that UUID, dropping what came after it.
- `WithResumeDropsTurn(value)` declares that resuming drops an
  unfinished turn.
- `WithAwaitInitialize()` makes the CLI read the initialize request
  before anything else, so hooks are registered before a resumed session
  re-runs a deferred tool call.

They may change or disappear with any CLI release; see
[Errors, shutdown and CLI versions](errors.md#experimental-options).

## See also

- [Examples](examples.md): `WithResume`.
- [options_flags.go](../options_flags.go) for the session options.
