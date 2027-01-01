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
3. **Read value, revision and sequence together**, in one transaction or one
   response, so that they describe the same version.
4. **Do all the work that can fail**, such as parsing, compiling and
   validating. An error keeps the current value.
5. **Never change a value after returning it.** Readers share it.
6. **Return when `ctx` is done.** A loader that does not is not called again
   until it returns, so the value goes stale.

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

A hint carries no data and may be lost, duplicated or late. Correctness does
not depend on it: `Run` loads on every interval anyway.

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
