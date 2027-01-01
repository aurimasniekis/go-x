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
it is busy, or when it is a constraint error that wraps neither
`auditchain.ErrDuplicate` nor `auditchain.ErrIDReused` (below).

## The same event twice

Event IDs are unique in the table. When the database refuses an event and one
with its ID is already stored, `Append`, `Write` and `WriteTx` (and so
`Recorder.Record` and `RecordTx`) read the stored event and say which it is:

- `auditchain.ErrDuplicate`: the same event is already recorded.
- `auditchain.ErrIDReused`: a different event has this ID. Yours is **not**
  recorded. It does not match `ErrDuplicate`, so code that drops duplicates
  does not drop it.

Both still satisfy `sqlitedb.IsConstraint` (a duplicate sequence number does
too, but wraps neither), and neither message holds event content. The refused
insert changes nothing and the transaction stays usable: you can go on
appending in it and commit.

## A writer that buffers

A sender that may deliver an event more than once sets `ID` and `Time` once,
keeps that event and sends it again unchanged. Then:

| Result of the write | Meaning | What to do |
| ------------------- | ------- | ---------- |
| `nil` | recorded (in your own transaction: once it commits) | drop it from the buffer |
| `ErrDuplicate` | already recorded | drop it from the buffer |
| `ErrIDReused` | another event has the ID | keep it: move it aside and alert. Sending it again cannot succeed, and it points to a bug in how IDs are made |
| any other error | not known to be recorded | keep it and send it again later |

```go
switch err := store.Write(ctx, e); {
case err == nil, errors.Is(err, auditchain.ErrDuplicate):
    // done
case errors.Is(err, auditchain.ErrIDReused):
    setAside(e) // do not retry, do not discard
default:
    retryLater(e)
}
```

A writer that appends a batch in one transaction handles `ErrDuplicate` and
`ErrIDReused` event by event and goes on, as above. Returning such an error
from the transaction function rolls the whole batch back, and a reused ID then
fails the batch every time. That holds for a batch with both an event and
another one under its ID: the first is appended, the second gets
`ErrIDReused`. Of two writers that add one ID at the same time through
`sqlitedb.DB.Tx`, one stores its event and the other gets the answer for its
content.

### What "the same" means

The comparison is of what the chain stores and hashes for the event, not of
your Go value:

- `Time` to the millisecond. The time zone and the sub-millisecond part are
  not stored.
- Every text field of `Action`, `Outcome`, `Reason`, `Actor`, `Target` and
  `Meta`, byte for byte.
- `Details` as JSON. The order of object keys, white space and string escapes
  are ignored, so an event that went through JSON is still the same. Numbers are
  compared by their text: `3` and `3.0` in a `json.Number` differ, and so does an
  integer above 2^53 that a decode into `float64` rounded (decode with
  `UseNumber` to keep it). An object that repeats a key is only the same byte
  for byte. Sealed details are opened to compare them.
- Not the place in the chain (sequence number and hashes).

A stricter answer than you expect usually means the sender did not keep the
event: a zero `Time` is filled from the clock on every attempt, and
`Recorder.Record` fills the time, actor and request metadata from each call's
context. A JSON round trip also replaces invalid UTF-8, so a text field that
held some comes back different.

### What cannot be told

- **Pruned events.** `Prune` deletes the event, ID and content, and keeps only
  the hash of the last deleted one. Its ID is accepted again, with the same or
  other content, and gets neither error. A sender that may resend after the
  retention period needs its own record of what it delivered.
- **Unreadable stored event.** If the lookup fails, or sealed details do not
  open (a lost key version, a Store without the sealer) and everything else is
  equal, the error wraps neither `ErrDuplicate` nor `ErrIDReused`. Retrying
  helps once the cause is gone, so limit the attempts.
- The stored event is taken as it is: this does not check the chain. Use
  `Verify` for that.

## Details

`Event.Details` is stored as JSON, or sealed (see [format.md](format.md)).
Values must be JSON-encodable. Do not put secrets in details unless the Store
has a sealer, and never put them in `Reason`, which is always plain.
