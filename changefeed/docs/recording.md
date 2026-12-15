---
title: Recording and pruning
weight: 20
summary: "Install the table, record changes in the caller's transaction, wake watchers after commit, read the log and prune it."
---

## The table

`changefeed.Schema` creates one `STRICT` table, `changes`, with an `AUTOINCREMENT`
sequence column so numbers are never reused, even after pruning everything,
and `at` in Unix milliseconds.
`changefeed.Install(ctx, q)` runs it (idempotent) and verifies the result: a
same-named table with other columns, or without `STRICT`, fails with
`ErrSchemaMismatch`. Or put `Schema` in a migration (see sqlmigrate) and call
`changefeed.Verify(ctx, q)` to check it. With SQLite pass the writer pool.

For another name: `changefeed.Table("order_changes")` has the same functions as
methods, `SchemaFor(name)` returns the SQL, `WithTable` sets the recorder's
table and `WithStreamTable` the handler's. Names must be plain identifiers
(`ErrInvalid` otherwise).

## Recording

`Recorder.Record(ctx, tx, change)` returns the new sequence number. `Type`,
`ID` and `Action` are required (`ErrInvalid` otherwise); `Scope` and `Version`
are optional. `Seq` and `At` are assigned. `At` is Unix milliseconds from
`WithClock`, default `time.Now`.

`tx` is a `changefeed.Tx`: a `Querier` plus `AfterCommit(func())`. `sqlitedb.Tx`
satisfies it. The recorder never begins, commits or rolls back the
transaction and does not keep `tx` after the call. The wake-up is registered
with `AfterCommit`, so it only happens if the transaction commits.

Changes carry identifiers only. Clients re-read the resource through your API,
which applies authorization again.

## Reading and pruning

- `Since(ctx, q, after, limit)`: up to `limit` changes after a sequence number.
- `Oldest` and `Latest`: the lowest and highest sequence numbers, 0 when empty.
- `Prune(ctx, q, before)`: deletes sequence numbers below `before` and
  returns how many. Pick the cut-off by your retention policy, for example the
  sequence number of the first change newer than a week, found with `Since`
  or a query on the `at` column. Run it from a periodic job.

Read with the reader pool and write (`Record`, `Prune`, `Install`) with the
writer pool or inside `DB.Tx`.

## Testing

Use an in-memory or temporary SQLite from `sqlitedb/sqlitetest` and
`httptest.NewServer` around the handler. A test that records, rolls back and
records again can assert that the stream shows only the committed change.
