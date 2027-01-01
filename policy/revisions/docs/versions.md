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

## Restoring a backup

A restored database holds lower sequences than followers may have seen, and it
will reach the same numbers again with other content. A follower that only
compares numbers, as `Load` does, then answers "unchanged" and keeps the old
document.

After a restore, activate what you want with a sequence above every one used
before:

```go
_, err := store.Activate(ctx, revisions.Activation{
    Name:         "rules",
    Number:       n,
    ExpectActive: n,
    MinSequence:  highestSeen + 1, // or far above it, if you do not know
}, validate)
```

Do this for every name that followers read. The store cannot detect a restore
by itself.

## Tables

`Install` creates `revisions` (one row per version) and `revision_heads` (one row
per name). `WithTables` changes the names, `SchemaFor` returns the SQL for your
own migrations and `Verify` checks the result. Every version's SHA-256 digest is
stored and compared when the content is read; a mismatch is `ErrCorrupt`. This
notices damaged or hand-edited content, not an attacker who can write the
database, who can rewrite the digest too.
