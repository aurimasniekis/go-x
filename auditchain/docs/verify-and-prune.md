---
title: Verifying and pruning
weight: 20
summary: "What Verify proves, how to anchor the chain head outside the database, and how Prune keeps the rest verifiable."
---

## Verify

`store.Verify(ctx)` walks the chain in one read transaction and returns a
`Result`. It checks that sequence numbers are consecutive, that each event's
previous hash is the hash of the event before it, and that each event hashes to
its recorded hash. The first failure sets `OK` to false, `BrokenAt` to the
sequence number and `Problem` to a sentence:

| Tamper | Reported as |
| ------ | ----------- |
| Edit a field of an event | hash mismatch (event modified) at that event |
| Delete an event | sequence gap at the next event |
| Reorder events | previous hash does not match at the first moved event |
| Delete a prefix and forge the prune anchor | anchor not backed by a retained `audit.pruned` event |

A broken chain is a result, not an error; the error is for a database that
cannot be read. Verify needs no key, even with sealed details.

## What Verify cannot see

The hash is unkeyed, so anyone who can write the whole database can recompute
every hash of a rewritten chain, and anyone who deletes the newest events leaves
a shorter, valid chain. Tamper evidence against such an attacker needs the head
(`HeadSeq`, `HeadHash`) exported regularly to somewhere they cannot write:
a log pipeline, a signed note, another system, on a schedule (a log pipeline, a signed note, another system)
on a schedule:

```go
res, _ := store.Verify(ctx)
publish(res.HeadSeq, res.HeadHash) // outside the database's reach
```

Later, compare: the chain must still contain that sequence number, with that
hash (`Query` with `AfterSeq: seq-1, Limit: 1` returns `Record.Hash`).

## Prune

`store.Prune(ctx, before)` deletes the oldest events recorded before `before`
and returns how many. It is a prefix cut: everything up to the newest event older
than `before` goes, and the newest event of the chain is never deleted.

Before deleting, the hash of the last deleted event is saved in the prune
anchor (`audit_prune`). `Verify` then starts at the first retained event
and links it to that hash, so the retained chain still verifies, and editing the
retained events or the anchor's hash is detected (`Result.PrunedThrough` shows the
cut). Each batch also appends an `audit.pruned` event (`ActionPruned`) with the
range, the count and the anchor hash (in its target ID and name, which are
hashed in plain columns), made by the actor on the context or a system actor.
`Verify` accepts the anchor only if a retained event of that action after it names
exactly the anchor's sequence number and hash; otherwise it reports a broken
anchor. A forger who moves the anchor forward must therefore append such an
event, which moves the head, and that is caught by the exported copy. The action
is reserved: `Append`, `Write` and `WriteTx` refuse an event whose action is
`audit.pruned` with an error wrapping `ErrReservedAction`, so only `Prune`
can record one.

The cut is decided against the chain as it was when `Prune` started and covers
the whole range even if event times are out of order; the events `Prune` appends
are not deleted by the same call.

`store.PrunePreview(ctx, before)` tells what that call would delete, without
writing anything: the number of events `Prune` would return and the summed
length of their stored column values. Use it to ask for confirmation or to
report what a retention setting would remove. The byte count is an estimate of
the data, not of the file space freed: it leaves out row and index overhead.
Both come from one read transaction, so events written afterwards can change
what `Prune` does. The table shrinks by less than the count, because `Prune`
appends an `audit.pruned` event per batch.

```go
events, bytes, err := store.PrunePreview(ctx, cutoff)
```

`store.Size(ctx)` measures the whole log in exactly the same way, to show the
total next to the preview. It counts every stored event, including the
`audit.pruned` ones and the newest event that `Prune` always keeps; pruned events
are not counted. An empty log gives 0, 0. It reads the whole table, so its cost
grows with the log.

```go
total, totalBytes, err := store.Size(ctx)
```

Pruning works in batches of 5000 events, one transaction each, so the writer is
never held for long. If it fails midway the finished batches stay done; call it
again. Pruning is irreversible: take a snapshot first (`sqlitedb.DB.Snapshot`) if
you may need the old events.

### Measuring what was removed

`store.PruneMeasured(ctx, before, check)` is `PruneChecked` (the check may be
nil) that returns a `PruneResult` with the `Events` and `Bytes` this call
removed:

```go
removed, err := store.PruneMeasured(ctx, cutoff, nil)
// removed is valid when err is not nil too.
log.Printf("removed %d events, %d bytes", removed.Events, removed.Bytes)
```

Which to use:

- `PrunePreview` before pruning, to say what would go. It writes nothing.
- `Prune` or `PruneChecked` when the count of events is enough.
- `PruneMeasured` when you need the size of what did go, for a report or a
  metric. A preview taken beforehand cannot tell you that: the cleanup may stop
  partway, or another one may remove some of the events first.

`Bytes` is measured like `PrunePreview` and `Size`, with the same limits, and the
`audit.pruned` events that the call appends are not subtracted. Each batch is
measured in its own transaction and counted only after it commits, so an error
returns exactly what the committed batches removed, and overlapping calls never
count an event twice. The cost: each deleted row is read once more inside the
write transaction, so each batch holds the write lock for longer. The log as a
whole is not read for it. The stored `audit.pruned` events are the same as with
`Prune`.

### Checking before each batch

`store.PruneChecked(ctx, before, check)` is `Prune` with a function that runs
first in each batch's transaction, before anything is read or changed there.
Use it when whether the cleanup may go on depends on something in the database,
such as a retention hold that can be set while the cleanup runs:

```go
errHold := errors.New("retention hold is set")

deleted, err := store.PruneChecked(ctx, cutoff, func(ctx context.Context, tx *sqlitedb.Tx) error {
    var holds int
    if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM retention_hold").Scan(&holds); err != nil {
        return err
    }
    if holds > 0 {
        return errHold
    }
    return nil
})
if errors.Is(err, errHold) {
    // deleted counts the batches committed before the hold was seen
}
```

An error from the check rolls back its batch and stops the cleanup. The batches
already committed stay deleted, and their count is returned with the error,
which `errors.Is` and `errors.As` see. A nil function behaves like `Prune`.

The check runs while the write lock is held:

- Use `tx` for this database. A nested `db.Tx` or a write through another
  handle waits for the lock that `tx` holds.
- Be quick: every other writer waits.
- Do not append to this chain or change its tables.
- Expect more than one call for one batch: a busy database retries the
  transaction. An error that satisfies `sqlitedb.IsBusy` is retried too.
- It also runs in the last transaction, which finds nothing left to delete, so
  an error there can come after everything was deleted.
