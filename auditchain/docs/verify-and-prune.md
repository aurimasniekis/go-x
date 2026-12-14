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

A broken chain is a result, not an error; the error is for a database that
cannot be read. Verify needs no key, even with sealed details.

## What Verify cannot see

Anyone who can write the whole database can recompute every hash, and anyone
who deletes the newest events leaves a shorter, valid chain. Defend against both
by storing the head elsewhere (a log pipeline, a signed note, another system)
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
anchor (`auditchain_prune`). `Verify` then starts at the first retained event
and links it to that hash, so the retained chain still verifies, and editing the
anchor or the retained events is still detected (`Result.PrunedThrough` shows the
cut). Each batch also appends an `audit.pruned` event (`ActionPruned`) with the
range, the count and the anchor hash, made by the actor on the context or a
system actor.

Pruning works in batches of 5000 events, one transaction each, so the writer is
never held for long. If it fails midway the finished batches stay done; call it
again. Pruning is irreversible: take a snapshot first (`sqlitedb.DB.Snapshot`) if
you may need the old events.
