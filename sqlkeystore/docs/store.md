---
title: Key store and schema
weight: 10
summary: "The two tables, how writes map to keyring's KeyStore contract, concurrency across processes and how to test."
---

`sqlkeystore.Install(ctx, db)` runs `sqlkeystore.Schema`: two tables,
`keyring_keys` and `keyring_canary`. Every statement is `IF NOT EXISTS`, so
call it on every start, or copy `Schema` into your migrations (for example
with `sqlmigrate`). The table names are fixed. Times are INTEGER Unix
microseconds, as everywhere in `sqlitedb`.

| Table | Rows |
| ----- | ---- |
| `keyring_keys` | One per key: `(purpose, version)` primary key, `wrapper_id`, `wrapped` (NULL once retired), `created_at`, `retired_at`. |
| `keyring_canary` | At most one, `id = 1`: `wrapper_id`, `wrapped`. |

Neither table holds plaintext key material: the data keys are wrapped by the
KEK, which stays outside the database.

## Concurrency

Each method is one `sqlitedb` transaction (`Tx` for writes, `ReadTx` for
reads), so busy retries and the single writer apply. The primary key makes
`CreateKey` the arbiter of concurrent starts: two processes that start on an
empty database both try version 1, one gets `keyring.ErrConflict`, and
`keyring.Load` reloads and uses the winner's key. `RewrapKey` and
`PutCanary` compare the current wrapper ID in the `WHERE` clause and report
`ErrConflict` or `ErrNotFound` as the contract says. A `Store` holds no state
besides the database and is safe for concurrent use.

A done context makes every method return an error wrapping `ctx.Err()`
without touching the database.

## Testing

```go
func TestKeyStore(t *testing.T) {
    keyringtest.Run(t, func(t *testing.T) keyring.KeyStore {
        db := sqlitetest.Open(t)
        if err := sqlkeystore.Install(t.Context(), db); err != nil {
            t.Fatal(err)
        }
        return sqlkeystore.New(db)
    })
}
```

Import `_ "modernc.org/sqlite"` in the test package so that the driver is
registered.
