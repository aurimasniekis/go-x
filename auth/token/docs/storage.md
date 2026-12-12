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
| `List(filter)` | Filter by owner, parent and revocation; order by `CreatedAt`, then `ID` |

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
