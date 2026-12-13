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
`version` (BIGINT, primary key), `name` (TEXT), `checksum` (TEXT) and
`applied_at` (BIGINT, Unix microseconds). Rows with an empty checksum are
not compared, which is what adopted rows should have.

## From a hand-written schema_migrations runner

Many small runners keep `schema_migrations(version, name, applied_at)`.
Two differences matter: the checksum column is missing, and `applied_at`
may hold milliseconds or seconds. Add the column once, before the first
`Up`, in your own startup code:

```sql
ALTER TABLE schema_migrations ADD COLUMN checksum TEXT NOT NULL DEFAULT '';
```

Old `applied_at` values are only read back by `Status` (as times far in the
past when they are milliseconds); nothing depends on them. Use
`WithTable` if the old table has another name.

Runners that numbered migrations 1..n by position and required no gaps work
unchanged: `sqlmigrate` accepts gaps but does not need them.

## From goose

Goose files load as they are: `Load` runs only the part between
`-- +goose Up` and `-- +goose Down`, and keeps `StatementBegin`/`StatementEnd`
lines as comments. Two differences:

- Each section runs in one `ExecContext` call instead of being split into
  statements, so the driver must accept several statements (see
  [running](running.md#drivers)).
- `-- +goose NO TRANSACTION` and `ENVSUB` are refused: every migration
  runs in a transaction and is not templated.

Goose keeps its versions in `goose_db_version`. Copy the applied ones once,
in the same transaction that creates the new table, before the first `Up`:

```sql
CREATE TABLE IF NOT EXISTS schema_migrations (
    version BIGINT NOT NULL PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at BIGINT NOT NULL
);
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
