---
title: Transactions and audit
weight: 35
summary: "Run the server's changes in your own SQL transaction, or let the server open one, with an audit entry that commits or rolls back together with the change."
---

Without extra setup the server writes step by step: approving a request takes
it, stores the grant, then the code. A store that implements
[`TxStore`](../tx.go) lets all of that commit or roll back as one, together
with your audit entry. `MemoryStore` implements it for tests; it ignores the
querier and cannot roll back.

## Let the server open the transaction

This is what you want for [`Handler`](../handler.go), and for the plain
`Decide`, `Token`, `Revoke`, `RevokeGrant`, `RevokeGrants`, `RotateClientSecret`,
`CreateClient`, `UpdateClient`, `DeleteClient` and `Register`. With sqlitedb:

```go
oauth.WithTransactor(func(ctx context.Context, name string, fn func(oauth.TxQuerier) error) error {
    return db.Tx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) })
}),
oauth.WithAuditTx(func(ctx context.Context, q oauth.TxQuerier, e oauth.Event) error {
    return rec.RecordTx(ctx, q, toAudit(e))
}),
```

`New` fails if the store is not a `TxStore`, or if `WithAuditTx` is set
without `WithTransactor`. These methods must then not be called inside
another write transaction: use the Tx methods there.

## Use your own transaction

Each call below writes through `q` only. `*sqlitedb.Tx` is a `TxQuerier`;
`NewTxQuerier` adapts a `*sql.Tx`.

```go
err := db.Tx(ctx, "consent", func(tx *sqlitedb.Tx) error {
    res, err = srv.DecideTx(ctx, tx, handle, oauth.Decision[Access]{UserID: uid, Approve: true, Payload: access})
    if err != nil {
        return err // nothing stays; the request can be decided again
    }
    return projects.RecordConsentTx(ctx, tx, res.GrantID)
})
// Redirect to res.RedirectURL only when err is nil. It holds the code: do not log it.
```

The token and revocation endpoints are split in two, because rate limits and
client authentication must stay outside a transaction: the client secret
backoff writes through its own connection, which with a single writer would
block, and a rollback would erase the failed attempt.

```go
req, oerr := srv.PrepareToken(ctx, ip, form, basic) // before the transaction
if oerr != nil {
    return answer(oerr)
}
var res oauth.TokenResult
err := db.Tx(ctx, "token", func(tx *sqlitedb.Tx) (err error) {
    res, err = srv.TokenTx(ctx, tx, req)
    return err // nil for a refusal too: commit it
})
switch {
case err != nil:
    // 500 server_error; rolled back
case res.Refused != nil:
    // answer res.Refused
default:
    // answer res.Response
}
```

`TokenResult.Refused` is not an error on purpose. A reused code or refresh
token is refused **and** revokes the grant: rolling back on the refusal would
undo the revocation.

| Plain | In your transaction |
| ----- | ------------------- |
| `DecideWith` | `DecideTx` |
| `Token` | `PrepareToken`, then `TokenTx` |
| `Revoke` | `PrepareRevoke`, then `RevokeTx` |
| `RevokeGrant` | `RevokeGrantTx` |
| `RevokeGrants` | `RevokeGrantsTx` |
| `RotateClientSecret` | `RotateClientSecretTx` |
| `CreateClient`, `UpdateClient`, `DeleteClient` | `CreateClientTx`, `UpdateClientTx`, `DeleteClientTx` |

A Tx method on a store without `TxStore` returns `ErrTxUnsupported` and
writes nothing. `Register` has no Tx form; `Authorize` writes only a pending
request and `Purge` works in batches.

A transaction function may run again after a busy rollback. The Tx methods
allow that: a `TokenRequest` or `RevokeRequest` can be used again, no rate
limit is taken twice and events wait for the commit.

## Who receives which event

| Events | Receiver |
| ------ | -------- |
| Client registered, evicted, created, updated or deleted, secret rotated, approved, denied, token issued or refreshed, refresh repeated, reuse detected, revoked | `WithAuditTx` if set, inside the transaction; else `WithAudit`, after the commit |
| Authorize, rejected | `WithAudit` |

Each event is delivered once, and `WithAudit` gets nothing for a change that
rolled back. An error of the `WithAuditTx` hook rolls the change back, with
one exception.

## A reused code or refresh token

An [accepted repeat](setup.md#repeated-refresh-tokens) of a refresh token is
not a reuse: it is a change like a first refresh, with the event
`refresh_repeated`, and a failing `WithAuditTx` hook rolls it back, its count
included. A second refresh token of one rotation is a reuse, with the reason
`repeated_refresh`, and the rules below apply to it.

The revocation that follows a reuse is never given up for the audit entry:

- A failing `WithAuditTx` hook does not roll it back. The revocation commits
  without the entry and the answer is `server_error`; the hook's error is in
  `errors.Unwrap` of it. `Handler` passes it to `WithErrorHook`; it logs
  nothing itself. What the hook wrote before failing commits too.
- A client that hangs up does not cancel it. The revocation runs on a context
  detached from the request, limited to 5 seconds.
- When the server's own transaction fails anyway (a failed commit, say), it
  revokes the grant in a second transaction, `oauth.revoke_reused`, and the
  event goes to `WithAudit` instead.

With `TokenTx` the transaction is yours, so the last step is too:

- Commit when the error is nil, whatever `Refused` says.
- Begin the transaction with `context.WithoutCancel(ctx)` and a timeout of your
  own, or a client that hangs up rolls it back.
- On a database where a failed statement aborts the transaction, run the
  hook's statements under a savepoint, or a failing hook still loses the
  revocation.

## Using a prepared request

A `TokenRequest` or `RevokeRequest` carries the result of client
authentication, which the Tx method does not repeat. Use it at once, only for
the HTTP request it was prepared from, retries included, and never store it.

## Implementing TxStore

Every method takes `q` right after `ctx`, uses it for the whole call, never
begins, commits or rolls back, and otherwise behaves like its plain form. See
[Implementing a store](storage.md#transactions).
