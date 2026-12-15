---
title: Key store and schema
weight: 10
summary: "The two tables, how writes map to keyring's KeyStore contract, concurrency across processes and how to test."
---

`sqlkeystore.Install(ctx, db)` creates the two tables of `sqlkeystore.Schema`,
`keyring_keys` and `keyring_canary`, and verifies them. Call it on every
start. If a table of that name already exists with other columns, or without
`STRICT`, `Install` fails with an error wrapping `ErrSchemaMismatch` and
changes nothing, instead of silently keeping the old table: see
[Upgrading from v0.1](#upgrading-from-v01).

Both tables are `STRICT`. Times are INTEGER Unix milliseconds (see
`sqlitedb.Millis`).

To keep the SQL in your own migrations (for example with `sqlmigrate`), copy
`Schema` and call `sqlkeystore.Verify(ctx, db)` afterwards: it fails with
`ErrTableMissing` or `ErrSchemaMismatch` when the tables differ.

## Other table names

`DefaultTables` are the names above. To use others, pass a `Tables` value to
the store and install the same names:

```go
tables := sqlkeystore.Tables{Keys: "app_keys", Canary: "app_canary"}
err := tables.Install(ctx, db) // or tables.Verify; SchemaFor(tables) returns the SQL
store := sqlkeystore.New(db, sqlkeystore.WithTables(tables))
```

Names must be plain identifiers; `New` panics and `Install` returns an
error wrapping `ErrInvalidOption` otherwise.

| Table | Rows |
| ----- | ---- |
| `keyring_keys` | One per key: `(purpose, version)` primary key, `wrapper_id`, `wrapped` (NULL once retired), `created_at`, `retired_at`. |
| `keyring_canary` | At most one, `id = 1`: `wrapper_id`, `wrapped`. |

Neither table holds plaintext key material: the data keys are wrapped by the
KEK, which stays outside the database.

## Upgrading from v0.1

v0.1 stored times as Unix microseconds in tables that were not `STRICT`.
The table names are unchanged. Convert an existing database once, in a
migration, before the first `Install`:

```sql
ALTER TABLE keyring_keys RENAME TO keyring_keys_old;
ALTER TABLE keyring_canary RENAME TO keyring_canary_old;
CREATE TABLE keyring_keys (
    purpose    TEXT    NOT NULL,
    version    INTEGER NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB,
    created_at INTEGER NOT NULL,
    retired_at INTEGER,
    PRIMARY KEY (purpose, version)
) STRICT;
INSERT INTO keyring_keys
SELECT purpose, version, wrapper_id, wrapped, created_at / 1000, retired_at / 1000
FROM keyring_keys_old;
CREATE TABLE keyring_canary (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB    NOT NULL
) STRICT;
INSERT INTO keyring_canary SELECT id, wrapper_id, wrapped FROM keyring_canary_old;
DROP TABLE keyring_keys_old;
DROP TABLE keyring_canary_old;
```

(`NULL / 1000` is `NULL`, so `retired_at` stays NULL for keys in use.)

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
