---
title: Implementing a store
weight: 30
summary: "Implement session.Store over a SQL database, the contract each method must keep, and how to check an implementation with sessiontest."
---

The manager keeps no state of its own; everything lives in a
`session.Store`. `MemoryStore` is enough for tests and single-process
tools. For anything else, implement the interface over your database.

## A table

One row per session. A PostgreSQL sketch:

```sql
CREATE TABLE sessions (
    id             text PRIMARY KEY,
    digest         bytea NOT NULL UNIQUE,      -- at most 64 bytes
    csrf_secret    bytea NOT NULL,             -- 32 bytes
    user_id        text NOT NULL,
    method         text NOT NULL,
    provider       text NOT NULL,
    auth_at        timestamptz NOT NULL,
    mfa_at         timestamptz,                -- NULL for the zero time
    limited        boolean NOT NULL,
    created_at     timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    ip             text NOT NULL,
    user_agent     text NOT NULL,
    data           jsonb NOT NULL,
    revoked_at     timestamptz,                -- NULL for the zero time
    revoke_reason  text NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id, created_at);
```

Never store the token itself. The digest is what the manager looks
sessions up by; the CSRF secret is only ever read together with the
session.

## The contract

- **Create** inserts the row and reports a repeated digest or ID as an
  error wrapping `session.ErrDuplicate` (map your unique-violation error).
- **ByDigest** returns the session and its CSRF secret, **including
  revoked sessions** (the manager tells them apart), or an error wrapping
  `session.ErrNotFound`.
- **Touch** moves `last_seen_at` forward only:
  `UPDATE ... SET last_seen_at = greatest(last_seen_at, $2) WHERE digest = $1`.
  No row: `ErrNotFound`.
- **Revoke** keeps the first revocation, atomically:
  `UPDATE ... SET revoked_at = $3, revoke_reason = $2 WHERE digest = $1 AND revoked_at IS NULL`.
  When no row changed, return an error wrapping `session.ErrRevoked` if
  the session exists and `ErrNotFound` if it does not. Of several
  concurrent calls exactly one may succeed: `Manager.Rotate` relies on
  it so that a token yields one new session, not two.
- **RevokeID** keeps the first revocation the same way but returns nil
  when the session is already revoked; it returns `ErrNotFound` only
  when no session with that ID belongs to that user.
- **RevokeIDReport** (optional, `session.ReportStore`) is the same update
  and also returns whether it changed a row:
  `UPDATE ... SET revoked_at = $4, revoke_reason = $3 WHERE user_id = $1 AND id = $2 AND revoked_at IS NULL`.
  Zero rows means false if the session exists and `ErrNotFound` if it
  does not. Exactly one of several concurrent calls may return true.
  `RevokeIDReportTx` (`session.ReportTxStore`) is the form in the
  caller's transaction.
- Keep `revoke_reason` as given: the middleware reads it to leave the
  cookie of a rotated session alone.
- **RevokeUser** revokes the user's unrevoked sessions except one ID and
  returns how many rows changed.
- **List** returns the user's unrevoked sessions, expired ones included,
  ordered by `created_at`, then `id`. The manager filters out the
  expired ones.
- **Purge** deletes rows that are revoked, have
  `expires_at <= expiredBefore`, or have `last_seen_at <= idleBefore`.
  It ignores retention: that is `PurgeRetained` below.

Return times as stored; rounding to microseconds is fine. Store the zero
`time.Time` of `MFAAt` and `RevokedAt` as `NULL` and turn `NULL` back into
the zero time. Return copies: callers may change what you return.
Honor the context in every method.

## Checking an implementation

The `sessiontest` package runs the contract as subtests:

```go
func TestSessionStore(t *testing.T) {
    sessiontest.Run(t, func(t *testing.T) session.Store {
        db := newTestDatabase(t) // a new, empty database or schema
        return sqlstore.New(db)
    })
}
```

Each check gets a fresh store. The checks use times at whole seconds and
treat a `nil` and an empty `Data` map as equal.

## Rotation and transactions

`Manager.Rotate` revokes the old session and then creates the new one,
in two calls. If the second fails, the user is signed out, which is the
safe outcome; no transaction is needed. If your store can do both in one
transaction, nothing in the manager prevents it, but the interface keeps
them apart so that simple stores stay simple.

## Optional interfaces

Implement these next to `Store` when you need them; `sessiontest.Run`
checks each one the store implements.

- `session.TxStore`: the same writes inside the caller's SQL transaction,
  see [sessions in your transaction](transactions.md).
- `session.ReauthStore`: `Reauthenticate`, for
  `Manager.Reauthenticate`. One conditional update that only moves the
  times forward, where a `NULL` argument stands for the zero time:
  `UPDATE sessions SET auth_at = greatest(auth_at, $2), mfa_at =
  greatest(mfa_at, $3) WHERE digest = $1 AND revoked_at IS NULL`
  (PostgreSQL's `greatest` skips `NULL`; SQLite's `max` does not, so keep
  zero times as `0` there). When no row changed, return `ErrRevoked` if the
  session exists and `ErrNotFound` if it does not.
- `session.ReauthTxStore`: the same as `ReauthenticateTx`, in the caller's
  transaction.
- `session.IDStore`: `ByID`, for `Manager.ValidateID`. Return the row with
  that `id`, revoked or not, or `ErrNotFound`.
- `session.RetentionStore`: `PurgeRetained`, required by `WithRetention`.
  Delete rows with `revoked_at <= revokedBefore`, `expires_at <=
  expiredBefore` or `last_seen_at <= idleBefore`. A row that was never
  revoked (`NULL`, or your stored zero time) must not match the first
  condition.
- `session.ScopeStore`: `RevokeScope`. Add a `scope text NOT NULL DEFAULT ''`
  column (indexed) holding `Session.Scope`, and revoke with
  `UPDATE sessions SET revoked_at = $2, revoke_reason = $3 WHERE scope = $1
  AND revoked_at IS NULL`, returning the rows affected. Stores that do not
  keep `Scope` keep working; scoped revocation is then unavailable.
