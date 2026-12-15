---
title: Moving from another runner
weight: 30
summary: Switch an existing database from goose, golang-migrate or a hand-written schema_migrations runner to sqlmigrate without re-running migrations.
---

A database that another runner migrated already has its schema. Moving it
to `sqlmigrate` means telling the new table which versions are applied,
once, then letting `Up` take over. Keep the migration files and their
version numbers as they are.

`sqlmigrate` records applied migrations in a table with the columns
`version` (INTEGER, primary key), `name` (TEXT), `checksum` (TEXT) and
`applied_at` (INTEGER, Unix milliseconds) in a `STRICT` table, and refuses a
table of the same name with other columns (`ErrSchema`). Rows with an empty
checksum are not compared, which is what adopted rows should have.

## From any other history table

`Migrator.ImportLegacy(ctx, db, table, opts...)` adopts a table with a
version column and optionally a name and an `applied_at` column into
`sqlmigrate`'s table: names come from the known migrations, checksums are
recomputed from their text, and times are converted to milliseconds.
`applied_at` may be an integer in seconds, milliseconds, microseconds or
nanoseconds (guessed per value, or fixed with `WithLegacyTimeUnit`) or text
(RFC 3339, `2006-01-02 15:04:05`, a number); a missing or NULL time takes the
Migrator's clock. Other column names: `WithLegacyColumns("v", "label", "at")`.
It is idempotent and imports in one transaction; the old table is left alone.

```go
n, err := m.ImportLegacy(ctx, db, "old_migrations")
```

An earlier `sqlmigrate` release kept its table with `BIGINT` columns and
microseconds. When you upgrade, rename it, then import it:

```sql
ALTER TABLE schema_migrations RENAME TO schema_migrations_old;
```

```go
n, err := m.ImportLegacy(ctx, db, "schema_migrations_old",
    sqlmigrate.WithLegacyTimeUnit(sqlmigrate.UnitMicroseconds))
```

Or convert it in SQL, in one transaction:

```sql
ALTER TABLE schema_migrations RENAME TO schema_migrations_old;
CREATE TABLE schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at INTEGER NOT NULL
) STRICT;
INSERT INTO schema_migrations
SELECT version, name, checksum, applied_at / 1000 FROM schema_migrations_old;
DROP TABLE schema_migrations_old;
```

## From a hand-written schema_migrations runner

Many small runners keep `schema_migrations(version, name, applied_at)`.
Two differences matter: the checksum column is missing, and `applied_at`
may hold milliseconds or seconds. Rename it
and use `ImportLegacy` (below), which adds the checksums.

Prefer `ImportLegacy`, which converts the times for you; `applied_at` is
only read back by `Status`. Rename the old table first, or use `WithTable`
for the new one.

Runners that numbered migrations 1..n by position and required no gaps work
unchanged: `sqlmigrate` accepts gaps but does not need them.

## From goose

Goose files load as they are: `Load` runs only the part between
`-- +goose Up` and `-- +goose Down`, and keeps `StatementBegin`/`StatementEnd`
lines as comments. Two differences:

- Each section runs in one `ExecContext` call instead of being split into
  statements, so the driver must accept several statements (see
  [running](running.md#drivers)).
- `-- +goose NO TRANSACTION` is honoured: the file loads with
  `Migration.NoTransaction` set (see [no-transaction migrations](#no-transaction-migrations)).
  `ENVSUB` is refused, as migrations are not templated.

### Import the goose history

Goose keeps its versions in `goose_db_version`. `Migrator.ImportGoose`
copies the applied ones into `sqlmigrate`'s table in one transaction. It
is idempotent, so it can stay in the startup code until every environment
has moved. It needs the goose table to exist, so check first on SQLite:

```go
func migrate(ctx context.Context, db *sql.DB, m *sqlmigrate.Migrator) error {
    var n int
    err := db.QueryRowContext(ctx,
        "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'goose_db_version'").Scan(&n)
    if err != nil {
        return err
    }
    if n == 1 {
        if _, err := m.ImportGoose(ctx, db, ""); err != nil {
            return err
        }
    }
    _, err = m.Up(ctx, db)
    return err
}
```

Only versions whose newest goose row has `is_applied` true are imported
(goose records a rollback as a new row), with the name of the known
migration and an empty checksum, so their text is not compared. A goose
version the new migration set does not know is imported too, and `Up`
then refuses it (`ErrUnknown` or `ErrTooNew`) rather than hiding it. The goose
table is left alone; drop it later.

Without the helper, the same can be done in SQL, in the transaction that
creates the new table, before the first `Up`:

```sql
CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at INTEGER NOT NULL
) STRICT;
INSERT INTO schema_migrations (version, name, checksum, applied_at)
SELECT version_id, '', '', 0
FROM goose_db_version
WHERE version_id > 0
GROUP BY version_id
HAVING max(is_applied) = 1;
```

Goose records a down migration as a new row with `is_applied` false, so for
a database that was migrated down, check the newest row per version
instead. Drop `goose_db_version` once every environment has moved.

## No-transaction migrations

Some statements cannot run inside a transaction: `VACUUM`, changing
`PRAGMA foreign_keys` (a no-op inside one) and, on PostgreSQL,
`CREATE INDEX CONCURRENTLY`. Goose marks such files with
`-- +goose NO TRANSACTION`; `Load` accepts that line anywhere in the file, and
the native `-- +sqlmigrate NO TRANSACTION`. In Go code set
`Migration.NoTransaction`.

Such a migration runs straight on the `DB` you pass to `Up`, and its version
is recorded in a separate statement only after it succeeded. The cost is
atomicity:

- If it fails half way, the statements that ran stay applied, no version is
  recorded and the next `Up` runs the file again from its first statement.
  Write it to be repeatable (`IF NOT EXISTS`, `DROP ... IF EXISTS`), or keep
  one statement per file.
- If the process dies after it ran but before the version was recorded, the
  same happens.
- `WithAfterEach` is not called for it, as there is no transaction.
- A `PRAGMA` only affects the connection that ran it. Pass a `*sql.Conn` (or
  a pool limited to one connection) to `Up` when the pragma has to stay set
  for the next migrations.

Pair it with snapshots (below) for a database where a half-applied
migration would hurt.

## Pruned pre-migration snapshots

`WithSnapshots(dir, keep, take)` takes a copy before each `Up` that has
something to apply and keeps only the newest `keep` files named
`pre-migrate-*.db` in `dir`:

```go
m, err := sqlmigrate.New(migs,
    sqlmigrate.WithSnapshots(filepath.Join(dataDir, "backups"), 5, store.Snapshot))
```

`take` is any `func(ctx, dst string) error` that writes a consistent copy
to the new file `dst`: `(*sqlitedb.DB).Snapshot` or your own `VACUUM INTO`.
Names carry the clock time (`WithClock`) and the versions, such as
`pre-migrate-20260102T030405.000000Z-v12-to-v14.db`. A failed snapshot stops
`Up` before anything changed; a failed prune is logged and ignored. It
also snapshots a new, empty database; use `WithBeforeApply` alone to skip
that.

## From golang-migrate

`<version>_<name>.up.sql` files load directly and `.down.sql` files are
skipped. golang-migrate also names its table `schema_migrations`, with the
columns `version` and `dirty` and a single row for the current version.
Either rename it first, or point `sqlmigrate` at a new table with
`WithTable("app_migrations")`, then record every version up to the current
one:

```go
migs, err := sqlmigrate.Load(dir)
if err != nil {
    return err
}
// current comes from golang-migrate's table; refuse to adopt a dirty one.
for _, mig := range migs {
    if mig.Version > current {
        break
    }
    if _, err := tx.ExecContext(ctx,
        "INSERT INTO app_migrations (version, name, checksum, applied_at) VALUES (?, ?, '', 0)",
        mig.Version, mig.Name); err != nil {
        return err
    }
}
```

## Check the result

Before switching the program over, build the `Migrator` and call
`Status` against a copy of the database: `Current` should be the old
runner's version, `Pending` only the migrations the old runner had not
applied, and `Err()` nil.

## A table of another shape

Up refuses to run when the migrations table exists but does not have the
columns sqlmigrate uses, for example the `schema_migrations` table that
golang-migrate keeps with only `version` and `dirty`. The read error is
returned and nothing is applied. Pick another table with `WithTable`, or
convert the old table first.
