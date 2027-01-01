---
title: Storage
weight: 2
summary: "The SQLite store, transactions, durability, audit events, notifications and pruning."
---

`MemoryStore` is for tests and single processes. `SQLiteStore` keeps requests
across restarts and may be shared by processes that open the same file. The
[approvaltest](../approvaltest/approvaltest.go) suite checks other stores.

`Install` creates the `approvals` and `approval_decisions` tables and checks
them. To use your own migrations, copy `Schema` and call `Verify`.
`WithTables` renames both.

## Durability

A use is spent by one `UPDATE`. With the `sqlitedb` default,
`synchronous=NORMAL`, a power loss or operating system crash can undo the last
commits, so a spent use can become available again after the operation has run.
Open the database with `sqlitedb.WithSynchronous(sqlitedb.SynchronousFull)`
where that matters. Restoring a backup has the same effect on uses spent since
the backup was taken.

## Transactions

The `Tx` methods write in your transaction (a `*sql.Tx` or `sqlitedb.Tx`; a
`*sql.DB` is refused). Roll back when one fails. Run the approved operation
only after the commit: rolling back gives the use back. A `*sql.Conn` without a
transaction is not detected and makes nothing atomic. A refusal that a
`audit.TxSink` writes in your transaction is lost when you roll back.

## Audit

`WithRecorder` records requests, votes, cancellations, revocations, uses,
requirement changes, invalidations and refusals. Parameters and comments are
not put into events; the digest identifies the operation. Expiry has no event.

A request, an approving vote and a use fail when their event cannot be
recorded, unless the requirement sets `AuditBestEffort`. Changes that only take
authority away are kept, and the loss goes to `WithAuditErrorHandler`.

A sink that implements `audit.TxSink` is written in the same transaction and
must use the same database. Any other sink is written while the transaction is
open: it must not write to that database, and its event remains if the commit
then fails.

## Notifications

`WithBus` publishes a `Change` after each stored change. It is a hint within
one process and can be dropped. `Wait` also polls (`WithPollInterval`).

## Limits

- Requests are never removed. Delete old rows of `approvals`; votes go with
  them.
- `WithMaxPending` limits pending requests per tenant and requester (default
  20). Approved, unused requests do not count.
- An operation's canonical form is at most 64 KiB.
