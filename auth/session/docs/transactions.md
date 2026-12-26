---
title: Sessions in your transaction
weight: 40
summary: "Create, rotate and revoke sessions in the caller's SQL transaction with TxStore, CreateTx and RotateTx, and signal streams only after commit."
---

A sign-in often changes more than the session: a login record, a
one-time code that must move to the new session, a recovery flag. The
session and those changes must commit or roll back together. The
manager's `Tx` methods write through a `session.Querier` you pass in.

## What the store needs

A store opts in by implementing `session.TxStore` next to `session.Store`.
Each method mirrors the plain one and takes the `Querier` right after `ctx`:
`CreateTx`, `ByDigestTx`, `RevokeTx`, `RevokeIDTx` and `RevokeUserTx`.
`ReauthenticateTx` on the manager also needs `session.ReauthTxStore`, and
`RevokeIDReportTx` needs `session.ReportTxStore`.
`*sql.DB`, `*sql.Tx`, `*sql.Conn` and the sqlitedb transaction satisfy
`Querier`. The store never begins, commits or rolls back, and never keeps
the `Querier`. `MemoryStore` implements `TxStore` and ignores it.

Without `TxStore` every `Tx` method returns `ErrTxUnsupported`; it never
writes outside your transaction.

## Using it

```go
tx, err := db.BeginTx(ctx, nil)
if err != nil {
    return err
}
defer tx.Rollback() //nolint:errcheck // no-op after Commit

token, s, err := m.CreateTx(ctx, tx, session.CreateInput{UserID: user.ID})
if err != nil {
    return err
}
// ... write the login record in tx ...
if err := tx.Commit(); err != nil {
    return err
}
```

`RotateTx` stores the new session and then revokes the old one in your
transaction. Roll back when it returns an error. Rotation revokes a session, so `RotateTx` (and `RevokeTx`,
`RevokeIDTx`, `RevokeIDReportTx`, `RevokeUserTx`) take a `session.TxQuerier`: a `Querier` with
`AfterCommit(func())`. The revocation signal ([streams](streams.md)) and
the audit event run there, so a rolled-back transaction signals nothing
and reports nothing. The sqlitedb transaction already has `AfterCommit`;
for a `*sql.Tx` wrap it with `session.NewTxQuerier` and run the callbacks
yourself after a successful commit:

```go
var done []func()
tq := session.NewTxQuerier(tx, func(f func()) { done = append(done, f) })
token, s, err := m.RotateTx(ctx, tq, oldToken, session.RotateInput{MFA: true})
// ... move one-time codes to s.ID in tx ...
if err := tx.Commit(); err != nil {
    return err
}
for _, f := range done {
    f()
}
```

`ReauthenticateTx` takes a `TxQuerier` too: its audit event runs after the
commit, and the session it returns is only true once you committed.

`CreateTx` takes a plain `Querier` and emits its audit event when the write
is done, before the commit.

## Testing a store

`sessiontest.Run` includes the transactional checks when the store
implements `TxStore`. They use a fake `Querier` whose every statement
fails, so they need no database or driver: a store that writes through
the `Querier` must fail and leave nothing behind, and one that ignores it
must behave like the plain methods. Prove atomicity against a real
database in your own tests: begin, write with a `Tx` method, roll back,
and assert nothing remains.
