---
title: Recording events
weight: 10
summary: "Append events in the caller's transaction through audit.Recorder or Store.Append, and what happens on rollback and under concurrency."
---

`auditchain.New(ctx, db, opts...)` creates the tables and returns a `Store`.
The Store is an `audit.TxSink`, so the usual path is the `audit.Recorder`:

```go
rec := audit.New(store)
err := db.Tx(ctx, "user.rename", func(tx *sqlitedb.Tx) error {
    if _, err := tx.ExecContext(ctx, "UPDATE users SET name = ? WHERE id = ?", name, id); err != nil {
        return err
    }
    return rec.RecordTx(ctx, tx, audit.Event{
        Action: "user.rename",
        Target: audit.Target{Kind: "user", ID: id},
    })
})
```

The change and its audit event commit or roll back together: after a rollback
there is no event, and the next event reuses its sequence number.
`Recorder.Record` (no transaction) writes the event in a transaction of its own.

## Recorder or Append

- `Recorder.RecordTx` and `Record` complete the event (ID, time, outcome, actor
  and metadata from the context), bound and filter its details, and validate it.
  Prefer them.
- `Store.Append(ctx, q, e)` stores `e` as given and returns the sequence
  number. It fills only an empty ID (`evt_` and a lowercase ULID, or the result of `WithIDFunc`) and a zero time (the clock from
  `WithClock`), and returns an error wrapping `audit.ErrInvalidEvent` for an
  empty action. Times are kept as Unix milliseconds; the sub-millisecond part is dropped.

`q` is any `audit.Querier`: `sqlitedb.Tx`, `*sql.Tx` or `*sql.Conn`. The Store never
begins, commits or rolls back it and does not keep it.

## Concurrency

Inside `sqlitedb.DB.Tx` the transaction is `BEGIN IMMEDIATE` on the single
writer, so two appends never read the same chain head. With another kind of
transaction (a deferred `*sql.Tx`) they may; the second append then fails, and the
chain never forks (the sequence number is the primary key). The error satisfies
`sqlitedb.IsBusy` (SQLite's busy-snapshot error, `database is locked`, when the
other transaction committed after this one began reading) or
`sqlitedb.IsConstraint` (duplicate sequence number). Retry the transaction when
it is busy, or when it is a constraint error that does not wrap
`auditchain.ErrDuplicate` (below).

## The same event twice

Event IDs are unique in the table. When the database refuses an event and one
with its ID is already stored, `Append`, `Write` and `WriteTx` (and so
`Recorder.Record` and `RecordTx`) return an error wrapping
`auditchain.ErrDuplicate`. A sender that may deliver an event more than once
sets the ID itself and treats that error as "already recorded":

```go
err := store.Write(ctx, e) // e.ID is the sender's
if errors.Is(err, auditchain.ErrDuplicate) {
    err = nil
}
```

- The error still satisfies `sqlitedb.IsConstraint`. A duplicate sequence
  number does too, but does not wrap `ErrDuplicate`.
- The refused insert changes nothing and the transaction stays usable: you
  can go on appending in it and commit.
- Only the ID is compared, not the content. If a reused ID could carry a
  different event, read the stored one and compare before dropping yours.
- The check covers stored events only. After `Prune` deletes an event, its ID
  is accepted again.

## Details

`Event.Details` is stored as JSON, or sealed (see [format.md](format.md)).
Values must be JSON-encodable. Do not put secrets in details unless the Store
has a sealer, and never put them in `Reason`, which is always plain.
