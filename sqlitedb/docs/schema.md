---
title: Table checks
weight: 40
summary: "VerifyTable and EnsureTable: check a table's columns against an expected set, for modules that own tables."
---

Modules that own SQL tables should not rely on a bare
`CREATE TABLE IF NOT EXISTS`: when a table of that name already exists with
other columns it is silently kept and fails later, at the first query.
`sqlitedb` has two helpers that turn this into a clear error.

## VerifyTable

`VerifyTable(ctx, q, table, want)` reads `PRAGMA table_info` and compares it
with the expected `[]Column`:

```go
want := []sqlitedb.Column{
    {Name: "id", Type: "TEXT", PK: 1},
    {Name: "state", Type: "TEXT", NotNull: true},
    {Name: "created_at", Type: "INTEGER", NotNull: true},
}
err := sqlitedb.VerifyTable(ctx, db.Read(), "jobs", want)
switch {
case errors.Is(err, sqlitedb.ErrTableMissing):
    // run the migration
case errors.Is(err, sqlitedb.ErrSchemaMismatch):
    // err lists every difference, e.g.
    // table "jobs": column created_at is INTEGER NOT NULL, want TEXT NOT NULL; unexpected column created_us
}
```

- Compared per column: name (exact), declared type (case-insensitive),
  NOT NULL and the primary-key position. Column order, defaults, CHECK
  constraints, indexes and the STRICT flag are not compared.
- NOT NULL is not compared for primary-key columns, because SQLite reports
  it only for STRICT tables.
- Extra columns are a mismatch, so an app that adds its own column to a
  module's table must not use `Verify` on it.
- `q` is anything with `QueryContext`: `*sql.DB`, `*sql.Tx`, `db.Read()`, or the
  `*sqlitedb.Tx` of a transaction.

A store module exposes this as `Verify(ctx, db)` so that apps which copy the
module's SQL into their own migrations can check the result.

## EnsureTable

`EnsureTable(ctx, x, table, ddl, want)` is the Install building block: it
refuses a mismatching existing table (before `ddl` runs), runs `ddl`, then
verifies the table. `ddl` is a script of idempotent statements (`CREATE TABLE
IF NOT EXISTS`, `CREATE INDEX IF NOT EXISTS`):

```go
err := db.Tx(ctx, "jobs.install", func(tx *sqlitedb.Tx) error {
    return sqlitedb.EnsureTable(ctx, tx, "jobs", jobsDDL, want)
})
```

Run several tables in one `Tx` to install them atomically.
