---
title: Implementing a store
weight: 20
summary: "Keep token records in your database: the Store contract, a SQL schema, and checking your implementation with tokentest."
---

The manager keeps records through the [`Store`](../store.go) interface,
which your application implements over its database. `MemoryStore` is
fine for tests and single-process tools; it loses everything on exit.

## The contract

| Method | Must |
| ------ | ---- |
| `Insert(r, digest)` | Store the record and its digest; `ErrDuplicate` when the ID or digest exists |
| `Get(id)` | Return the record, revoked or not; `ErrNotFound` |
| `ByDigest(digest)` | Exact match on the digest bytes, revoked or not; `ErrNotFound` |
| `Touch(id, at, ip, ifBefore)` | Set last use only when it is unset or before `ifBefore`; `ErrNotFound` |
| `Revoke(id, at)` | Set `RevokedAt` on the record and all descendants not yet revoked, also below records already revoked; `ErrNotFound` |
| `List(filter)` | Filter by owner, parent, purpose and revocation; order by `CreatedAt`, then `ID` |

`Insert` with an empty digest stores a secretless purpose token: index
nothing (a SQL column must allow NULL, with the unique index ignoring it),
so any number can be stored and `ByDigest` never returns them.

Wrap `ErrNotFound` and `ErrDuplicate` (`fmt.Errorf("...: %w",
token.ErrNotFound)`) so the manager can recognize them. Return every
other failure as it is: the manager wraps it and passes it to the caller.

Zero times and the zero `netip.Addr` mean "unset"; store them as NULL.
Times need at least one-second precision. The scope type `S` is yours:
a column per field, a JSON column, or a join table.

## A SQL schema

```sql
CREATE TABLE api_tokens (
    id           TEXT PRIMARY KEY,
    digest       BYTEA NOT NULL UNIQUE,
    name         TEXT NOT NULL,
    owner_id     TEXT NOT NULL,
    parent_id    TEXT REFERENCES api_tokens (id),
    hint         TEXT NOT NULL,
    scope        JSONB NOT NULL,
    cidrs        TEXT[] NOT NULL DEFAULT '{}',
    created_at   TIMESTAMPTZ NOT NULL,
    expires_at   TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    last_used_ip INET,
    revoked_at   TIMESTAMPTZ
);
CREATE INDEX api_tokens_owner ON api_tokens (owner_id, created_at, id);
CREATE INDEX api_tokens_parent ON api_tokens (parent_id);
```

The unique index on `digest` is the lookup path of every request and
detects duplicates. Map a unique violation to `ErrDuplicate` and
`sql.ErrNoRows` to `ErrNotFound`.

`Touch` is one conditional update; a row count of zero is not an error
unless the row does not exist:

```sql
UPDATE api_tokens SET last_used_at = $2, last_used_ip = $3
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < $4);
```

`Revoke` walks the tree with a recursive query and keeps earlier
revocation times:

```sql
WITH RECURSIVE tree AS (
    SELECT id FROM api_tokens WHERE id = $1
    UNION
    SELECT t.id FROM api_tokens t JOIN tree ON t.parent_id = tree.id
)
UPDATE api_tokens SET revoked_at = $2
WHERE id IN (SELECT id FROM tree) AND revoked_at IS NULL;
```

Check first that the ID exists so that an unknown ID returns
`ErrNotFound`. Run both statements in one transaction.

Keep revoked and expired rows for a while for the audit trail, then delete
them in a periodic job; the manager never deletes.

## Checking your store

Package `tokentest` runs the contract against your implementation. Give
it a function that returns a new, empty store (for example on a fresh
schema or inside a rolled-back transaction) and one that makes sample
scopes:

```go
func TestTokenStore(t *testing.T) {
    tokentest.Run(t, func(t *testing.T) token.Store[Scope] {
        db := newTestDB(t) // fresh schema, cleaned up with t.Cleanup
        return NewTokenStore(db)
    }, func(i int) Scope {
        return Scope{Perms: []string{fmt.Sprint("perm", i)}}
    })
}
```

The suite covers round-tripping every field, duplicates, missing records,
conditional touches, cascading and idempotent revocation, list filters
and order, defensive copies and context cancellation. Scopes are compared
with `reflect.DeepEqual`, so make the sample function return values your
store reproduces exactly (for example no nil-versus-empty slice
differences).

## Public identifiers (optional)

A manager whose format comes from `NewPublicIDFormat` needs
`token.PublicIDStore`: `ByPublicID(ctx, publicID)`, returning the record,
revoked or not, or `ErrNotFound`. Implementing it also means:

- `Insert` and `InsertTx` save `Record.PublicID`, and every method that
  returns records returns it;
- `Insert` returns `ErrDuplicate` when a non-empty identifier is taken;
- any number of records may have an empty one.

With the schema above, add a nullable column and store NULL for an empty
identifier:

```sql
ALTER TABLE api_tokens ADD COLUMN public_id TEXT;
CREATE UNIQUE INDEX api_tokens_public_id ON api_tokens (public_id);
```

`tokentest.Run` checks this for stores that implement the interface and
skips it for the others.

## Updates (optional)

`Manager.Rename` and `Manager.SetExpiry` need `token.Updater`:
`Update(ctx, id, fn func(*token.Record[S]) error) error`. Read the record
(lock the row in SQL), call `fn` with a copy, and if it returns nil save only
`Name` and `ExpiresAt` from the copy, in one atomic step; if `fn` returns an
error write nothing and return an error wrapping it. `ErrNotFound` for an
unknown ID, without calling `fn`. Revoked records are passed to `fn` too, and
`fn` must not call the store. A store without it keeps working: the two
methods return `ErrUpdateUnsupported`. For the Tx methods also implement
`token.TxUpdater` (`UpdateTx` with a `Querier`). `tokentest.Run` and
`tokentest.RunTx` check both and skip them when the store lacks them.

## Revoke reports (optional)

`Manager.RevokeReport` needs `token.RevokeReporter`:
`RevokeReport(ctx, id, at) (bool, error)` does what `Revoke` does and returns
whether it set `RevokedAt` on any record. Take the answer from the update's
affected row count, never from an earlier read, so that concurrent calls
cannot both get true. An unknown ID still returns `ErrNotFound`. In SQL,
`Revoke` can then call it and drop the bool. For `RevokeReportTx` also
implement `token.TxRevokeReporter`. A store without these keeps working: the
two methods return `ErrRevokeReportUnsupported`. `tokentest.Run` and
`tokentest.RunTx` check both and skip them when the store lacks them.

## Transactions

To let `Manager.IssueTx`, `RevokeTx`, `IssuePurposeTx`, `RevokeOwnerTx`, `FindPurposeTx` and
`ValidateIDTx` run in the caller's transaction, also implement `token.TxStore`: `InsertTx`,
`GetTx`, `ListTx` and `RevokeTx`, each the same as the plain method but with a
`token.Querier` (`*sql.DB`, `*sql.Tx`, `*sql.Conn` or `sqlitedb.Tx`) right after
`ctx`. Use only that querier for the call; never begin, commit or roll back, and
never keep it. Without `TxStore` the manager returns `ErrTxUnsupported` and
writes nothing. `MemoryStore` implements it and ignores the querier.

```go
tx, err := db.BeginTx(ctx, nil)
// ...
defer tx.Rollback() //nolint:errcheck // no-op after Commit
raw, rec, err := m.IssueTx(ctx, tx, token.IssueInput[Scope]{OwnerID: "u1"})
// ...
return tx.Commit()
```

The audit hook runs before the caller commits, so an event can be reported for a
transaction that later rolls back. Check the transactional path with
`tokentest.RunTx`, passing a function that returns your transaction as
`newQuerier` (nil uses `tokentest.FakeQuerier`, enough for stores that ignore
the querier). See [transactions](https://aurimasniekis.github.io/go-x/docs/transactions/).

## Purpose tokens

`Manager.IssuePurpose` creates a record with a `Purpose` and no secret, for internal grants
such as a pending email verification: it returns only the record, stores an empty digest, and the
token can never authenticate. `Manager.FindPurpose(ctx, ownerID, purpose)` returns the newest
active one, or `ErrNotFound`; revoke it with `Revoke` like any token. Ordinary tokens may carry a
`Purpose` too.

`FindPurpose` re-checks purpose and owner on every record the store returns, and skips records with
a revoked ancestor or a refused owner, so a store that predates `Filter.Purpose` fails safe instead
of returning the wrong token. `Authenticate` never looks up an empty digest, and `Issue` refuses a
hasher that returns one.

### Migrating an existing store

Stores written before purpose tokens must: add a nullable `purpose` column and persist
`Record.Purpose`; allow a NULL (or empty) digest, since secretless records have none, and keep it
out of the unique index; return `ErrNotFound` from `ByDigest` for an empty or nil digest; and honour
`Filter.Purpose` in `List`. `tokentest.Run` checks all of this, so it fails for an un-migrated store.
