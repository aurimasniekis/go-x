# sqlmigrate

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sqlmigrate.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sqlmigrate)

Forward-only SQL schema migrations for any `database/sql` driver:
numbered SQL files (usually embedded) or Go functions, each applied in its
own transaction, checksums that catch edited migrations, and refusal of
unknown, out-of-order or too-new versions. The package itself uses only the
standard library; its tests use `modernc.org/sqlite`.

## Install

```sh
go get github.com/aurimasniekis/go-x/sqlmigrate@latest
```

## Usage

```go
//go:embed migrations/*.sql
var files embed.FS

func migrate(ctx context.Context, db *sql.DB, log *slog.Logger) error {
    dir, err := fs.Sub(files, "migrations")
    if err != nil {
        return err
    }
    migs, err := sqlmigrate.Load(dir) // 0001_create_users.sql, 0002_...
    if err != nil {
        return err
    }
    m, err := sqlmigrate.New(migs, sqlmigrate.WithLogger(log))
    if err != nil {
        return err
    }
    _, err = m.Up(ctx, db)
    return err
}
```

## Behavior

- **Files**: `Load` reads `<version>_<name>.sql` files from the root of an
  `fs.FS`. `.up.sql`/`.down.sql` pairs (golang-migrate) and goose files
  (`-- +goose Up`/`Down`) work too: only the up part runs. Other files are
  ignored.
- **Order**: migrations run in version order, each in its own transaction
  with the row that records it in `schema_migrations` (version, name,
  checksum, applied_at in Unix microseconds UTC). The table is created when
  missing; `WithTable` renames it.
- **Refusals**: before applying anything, `Up` refuses a database with a
  version newer than every known migration (`ErrTooNew`), an applied
  version that is not known (`ErrUnknown`), an applied SQL migration whose
  text changed (`ErrChecksum`) or a pending migration below the current
  version (`ErrOutOfOrder`). `Status` lists all of these without
  migrating.
- **No transaction**: a file with `-- +goose NO TRANSACTION` (or
  `-- +sqlmigrate NO TRANSACTION`) loads with `NoTransaction` set and runs
  outside a transaction, for `VACUUM`, `PRAGMA foreign_keys` and similar. Its
  version is recorded only after it succeeded; if it fails half way, what ran
  stays and it runs again next time, so write it to be repeatable.
- **Failures**: a failed migration is rolled back and returned as a
  `*MigrationError`; the ones before it stay applied. There are no down
  migrations.
- **Snapshots**: `WithSnapshots(dir, keep, take)` calls `take` to write a copy
  before each `Up` that has work and keeps the newest `keep` files.
- **Goose**: `Migrator.ImportGoose` records the versions in `goose_db_version`
  once, idempotently, so `Up` does not repeat them.
- **Hooks**: `WithBeforeApply` runs once before anything is applied; `WithAfterEach` runs inside each migration's transaction
  (for example a foreign key check).
- **Drivers**: SQL runs in one `ExecContext` call, so files with several
  statements need a driver that accepts them. PostgreSQL drivers need
  `WithPlaceholder` for `$1`-style arguments.
- **Concurrency**: a `Migrator` is immutable and safe for concurrent use; it
  does not lock the database, so run `Up` from one process at a time.
- **Defaults**: table `schema_migrations`, `?` placeholders, checksums
  checked, `time.Now`, no logging, no hooks.

Guides: [writing and running migrations](docs/running.md),
[refusals, checksums and repairs](docs/refusals.md) and
[moving from another runner](docs/adopting.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
