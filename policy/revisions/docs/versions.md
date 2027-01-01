---
title: Versions and activation
weight: 10
summary: "Append drafts, activate and roll back without losing updates, change several names at once, prune, and restore a backup."
---

## Two numbers to expect

A name has a **latest** number (the newest version appended) and an **active**
number (the version in use). Both start at none.

| Call | You pass | When it is stale |
| ---- | -------- | ---------------- |
| `Append(ctx, draft, expectLatest)` | the latest number you saw, 0 for a new name | `ErrConflict`, nothing written |
| `Activate(ctx, activation, validate)` | the active number you saw in `ExpectActive`, 0 if none | `ErrConflict`, nothing changed |

`ExpectActive` does not see a change that went away again: if someone
activates 2 and rolls back to 1 while you hold "active is 1", your activation
still succeeds. For an activation prepared ahead of time, set
`ExpectSequence` to the sequence you saw too: every activation raises it, and
a difference is `ErrConflict`. It is not compared when 0.

There is no "whatever is there" value. On `ErrConflict`, read again, show the
user what changed and let them decide; do not retry blindly.

Over HTTP, send the number as an `ETag` and require `If-Match` on writes.

## Rollback

A rollback is an activation of an older number. The validator runs again, so a
document that no longer passes today's checks is refused. The sequence grows,
so followers take the rollback as a newer state.

Once a name has an active revision it keeps one: there is no deactivation. To
switch something off, activate a document that says so.

## Several names together

```go
err := db.Tx(ctx, "rules.activate", func(tx *sqlitedb.Tx) error {
    for _, a := range activations {
        if _, err := store.ActivateTx(ctx, tx, a, validate); err != nil {
            return err // nothing is activated
        }
    }
    // An audit record written through tx commits with the change.
    return nil
})
```

The validator sees one document at a time. If documents must agree with each
other, check that in the same function, after the activations, reading them with
`ActiveTx` and returning an error; or keep them in one document.

With SQLite there is one writer, and it is held while the validator runs. Keep
it quick here, or use `Activate`, which validates before it takes the lock and
then checks the numbers again.

## Pruning

`Prune(ctx, name, keep)` keeps the `keep` newest versions and the active one.
Versions it deletes are gone: they cannot be read or rolled back to. It does not
remember what was active before, so a much older version that you activated last
week is pruned like any other. Numbers are never reused.

Pruning is one `DELETE` under the write lock, so a large backlog blocks other
writers for seconds. Run it regularly.

## Restoring a backup

**Stop every process that has the database open first.** Replace the file as the
[sqlitedb backup guide](https://github.com/aurimasniekis/go-x/blob/main/sqlitedb/docs/backups.md) describes. A process that still has the old file open goes on reading and
writing it: its reads succeed, so followers believe they are current, and its
activations are lost.

**Activate what you want before any follower starts**, for example from a
one-off command. A follower that starts first remembers nothing, so it takes
the version that was active in the backup and counts it as current: rules you
tightened after the backup are loose again until the activation.

A restored database holds lower sequences than followers may have seen, and it
will reach the same numbers again with other content. `Load` compares the
digest too and returns the new document, but a follower that orders by
sequence, as `policy/live` does, refuses it if it kept running. So activate with
a sequence above every one used before:

```go
_, err := store.Activate(ctx, revisions.Activation{
    Name:         "rules",
    Number:       n,
    ExpectActive: n,
    // Or, if you do not know it, something no name has reached, such as
    // 1_000_000_000. The limit is revisions.MaxMinSequence.
    MinSequence: highestSeen + 1,
}, validate)
```

Do this for every name that followers read, and for names that are read as one
set in one transaction (`ActivateTx`): otherwise a follower that kept running can
take a set with one new and one restored document. Then start the processes. The
store cannot detect a restore by itself.

## Power loss

`sqlitedb` opens databases with `synchronous=NORMAL` by default. With it, an
activation that returned success can be gone after a power cut or an operating
system crash, which also undoes an emergency rollback, and its sequence is then
used again, as after a restore. To keep every commit, open the database with
`sqlitedb.WithSynchronous(sqlitedb.SynchronousFull)`, which makes writes
slower.

## Tables

`Install` creates `revisions` (one row per version) and `revision_heads` (one row
per name). `WithTables` changes the names, `SchemaFor` returns the SQL for your
own migrations and `Verify` checks the result. Every version's SHA-256 digest is
stored and compared when the content is read; a mismatch is `ErrCorrupt`.

The digest finds accidental damage to content, and nothing else. It does not
cover the head, the author or the note: someone who writes the database by hand
can make a draft active that was never validated, or copy another version's
content and digest into a row, with no error. Whoever can write the database
can activate anything, so validate a document again when you load it.

`CHECK` constraints refuse impossible numbers and sequences. `Verify` does not
compare them: keep them if you copy the SQL into your own migrations.
