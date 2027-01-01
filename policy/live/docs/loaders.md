---
title: Loaders
weight: 20
summary: Write a loader, send hints, and recover a source whose sequence went back.
---

A [`Loader`](../value.go) is the only link between a `Value` and its source:

```go
type Loader[T any] func(ctx context.Context, have uint64) (live.Snapshot[T], error)
```

## Rules

1. **Sequences start at 1 and grow with every new version**, including a
   rollback: going back to old content is a new version with a higher
   sequence.
2. **Return `ErrUnchanged` only when the sequence equals `have`.** With `<=`
   instead, a source that went back would keep confirming the newer value.
   Return it as it is: wrapped or joined with another error, it is a failed
   load.
3. **Read value, revision and sequence together**, in one transaction or one
   response, so that they describe the same version.
4. **Do all the work that can fail**, such as parsing, compiling and
   validating. An error keeps the current value.
5. **Never change a value after returning it.** Readers share it.
6. **Return when `ctx` is done.** A loader that does not is not called again
   until it returns, so the value goes stale.
7. **Depend only on the source, never on who asked.** A load is shared, so
   `ctx` carries no caller's values, such as a tenant or a trace. Give the
   loader what it needs when you build it.

A `Value` calls its loader from one goroutine at a time. Do not call
`GetFresh` on a `Value` from its own loader: it would wait for itself.

Put everything that must change together into one value. Two `Value`s swap
independently, so a reader can see a new one beside an old one.

## Hints

Call `Kick` when something says the source changed: a notification from a
message bus, a server-sent event, or your own write.

```go
value.Kick() // never blocks; kicks that pile up merge
```

A hint only wakes `Run`: it carries no data and confirms nothing. It may be
lost, duplicated or late, and correctness does not depend on it, since `Run`
loads on every interval anyway. After a failed load `Run` waits at least the
first backoff step, so a stream of hints cannot hammer a broken source.

## Reacting to a change

```go
stop := value.OnChange(func(s live.Snapshot[Flags]) {
    // Re-check whatever depends on the old version.
})
defer stop()
```

Calls are made one at a time. A call already being delivered when `stop`
returns may still start and run to its end.

## A sequence that went back

Restoring a database from a backup can lower the sequence. Running processes
keep the newer snapshot, report `ErrSequenceRegressed` in `Status`, and go
stale after the maximum age: they refuse rather than use either version.

To recover, publish the version you want again with a sequence **above the
highest one any process has seen** (`Status` shows it). For a table of
versions, insert the content as a new row with that number. Restarting the
processes also works, since a new process accepts whatever it loads first.

Two cases cannot be detected:

- A process that starts after the restore has never seen the higher sequence
  and accepts the restored version.
- A restored source that has since reused the sequence a process holds is
  only noticed if the loader returns the snapshot, which then reports
  `ErrRevisionConflict` for another revision. A loader that answers
  `ErrUnchanged` from the number alone confirms the old value. After a
  restore, jump the sequence past every one used before.
