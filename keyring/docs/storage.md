---
title: Store the keys
weight: 30
summary: "Implement the KeyStore interface over a database: the contract, a SQL schema, compare-and-swap writes, and the keyringtest conformance suite."
---

The keyring persists two things through [`KeyStore`](../store.go): the
wrapped data keys and the canary. Neither is plaintext key material: both
are encrypted by the key wrapper. Keep them in the same database as the
values they protect, so that backups contain both and restore together;
keep the KEK out of it.

## Contract

| Method | Must |
| ------ | ---- |
| `Keys` | Return every key, retired ones included, in any order. |
| `CreateKey` | Insert, or return `ErrConflict` when the purpose and version exist (retired or not). |
| `RetireKey` | Set `RetiredAt` and erase `Wrapped`; `ErrNotFound` if missing; no change if already retired. |
| `RewrapKey` | Replace `WrapperID` and `Wrapped` only if the key is not retired and its `WrapperID` matches; else `ErrConflict` (`ErrNotFound` if missing). |
| `Canary` | Return the canary or `ErrNotFound`. |
| `PutCanary` | With an empty `fromWrapperID`, insert or `ErrConflict`; else replace only if the current `WrapperID` matches, else `ErrConflict`. |

Return `keyring.ErrNotFound` and `keyring.ErrConflict` (or errors
wrapping them): the keyring branches on them to retry concurrent starts
and to report concurrent rotations. Copy byte slices in and out.

Honor `ctx` in every method: once it is done, return an error that wraps
`ctx.Err()` and change nothing. `keyringtest` checks this too.

`ErrConflict` from `CreateKey` is what makes concurrent processes safe:
two processes starting on an empty database both try to create version 1,
one wins, and the other reloads and uses the winner's key. Back it with a
primary key or unique index, not a read-then-write check.

## SQL schema

```sql
CREATE TABLE keyring_keys (
    purpose    TEXT    NOT NULL,
    version    BIGINT  NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BYTEA,                    -- NULL once retired
    created_at TIMESTAMPTZ NOT NULL,
    retired_at TIMESTAMPTZ,
    PRIMARY KEY (purpose, version)
);

CREATE TABLE keyring_canary (
    id         SMALLINT PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT  NOT NULL,
    wrapped    BYTEA NOT NULL
);
```

The writes map to single statements:

```sql
-- CreateKey: a unique violation is ErrConflict
INSERT INTO keyring_keys (purpose, version, wrapper_id, wrapped, created_at) VALUES ($1, $2, $3, $4, $5);

-- RetireKey: 0 rows and no such key is ErrNotFound
UPDATE keyring_keys SET retired_at = $3, wrapped = NULL
 WHERE purpose = $1 AND version = $2 AND retired_at IS NULL;

-- RewrapKey: 0 rows is ErrConflict, or ErrNotFound when the key does not exist
UPDATE keyring_keys SET wrapper_id = $4, wrapped = $5
 WHERE purpose = $1 AND version = $2 AND wrapper_id = $3 AND retired_at IS NULL;

-- PutCanary with fromWrapperID = '': a unique violation is ErrConflict
INSERT INTO keyring_canary (id, wrapper_id, wrapped) VALUES (1, $1, $2);
-- PutCanary otherwise: 0 rows is ErrConflict
UPDATE keyring_canary SET wrapper_id = $1, wrapped = $2 WHERE id = 1 AND wrapper_id = $3;
```

Erasing `wrapped` on retirement makes it final in the live database, but
older backups still hold the key. Expire backups on a schedule if
retirement must also cover them.

## Test your store

Package `keyringtest` runs the contract checks, and a keyring end to end,
against your implementation:

```go
func TestKeyStore(t *testing.T) {
    keyringtest.Run(t, func(t *testing.T) keyring.KeyStore {
        db := newTestDatabase(t) // a new, empty database, cleaned up with t.Cleanup
        return sqlstore.New(db)
    })
}
```

The checks use whole-second timestamps, so stores may truncate times to
microseconds. They include calls with a canceled context, which every
method must refuse without changing the store. `keyring.MemoryStore` passes the same suite; use it in
tests and examples, never in production, since its keys vanish with the
process.
