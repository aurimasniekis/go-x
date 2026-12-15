---
title: Writing and running migrations
weight: 10
summary: Lay out migration files, embed them, mix in Go migrations, run them at startup with a snapshot hook, and set up PostgreSQL, MySQL and SQLite drivers.
---

`sqlmigrate` applies numbered migrations in order, once each, and records
them in a table. This page covers the everyday path: writing files, running
them when the program starts and the driver details that matter.

## Lay out the files

Put one file per change in a directory next to the code that opens the
database:

```text
internal/store/migrations/
    0001_create_users.sql
    0002_create_notes.sql
    0003_index_notes_user.sql
```

- The version is the number before the first underscore; leading zeros are
  only for sorting in a file listing (`0001` and `1` are the same version,
  so both at once is an error). Versions must be positive and unique;
  gaps are fine.
- The name after the underscore is recorded and shows in logs and errors.
- Files that do not end in `.sql`, files starting with `.` and
  subdirectories are ignored, so a README can live there.
- Never edit a migration after it has run anywhere: add a new one. The
  checksum check catches edits (see [refusals](refusals.md)).

Embed the directory and narrow it to its root:

```go
//go:embed migrations/*.sql
var migrationFiles embed.FS

func migrations() ([]sqlmigrate.Migration, error) {
    dir, err := fs.Sub(migrationFiles, "migrations")
    if err != nil {
        return nil, err
    }
    return sqlmigrate.Load(dir)
}
```

## Go migrations

Some changes are easier in Go: backfilling a column from data that needs
parsing, rewriting JSON documents. Give them a version like any other and
append them to the loaded files:

```go
migs, err := migrations()
if err != nil {
    return err
}
migs = append(migs, sqlmigrate.Migration{
    Version: 4,
    Name:    "split_display_names",
    Func: func(ctx context.Context, tx *sql.Tx) error {
        // Read and write through tx only; do not commit or roll back.
        return splitNames(ctx, tx)
    },
})
m, err := sqlmigrate.New(migs)
```

`New` sorts the set and rejects duplicates, so a Go migration and a file
cannot share a version. Go migrations have no checksum.

## Run at startup

Run `Up` before the program serves anything. Build the `Migrator` once;
it can be reused and shared.

```go
m, err := sqlmigrate.New(migs,
    sqlmigrate.WithLogger(logger),
    sqlmigrate.WithBeforeApply(func(ctx context.Context, from, to int64) error {
        if from == 0 {
            return nil // new database: nothing to keep
        }
        return snapshot(ctx, db, from, to)
    }),
)
if err != nil {
    return err
}
res, err := m.Up(ctx, db)
if err != nil {
    return fmt.Errorf("migrate database: %w", err)
}
logger.Info("schema ready", "from", res.From, "version", res.To)
```

The `WithBeforeApply` hook runs only when there is something to apply,
after all refusal checks passed. For SQLite a snapshot is one statement,
`VACUUM INTO 'path'`, written to a new file; elsewhere call the database's
backup tool. When the hook fails, nothing is applied.

To check a schema without changing it (a read-only replica, a
`--check` flag, a health endpoint), call `Status` and look at
`Pending` and `Err()`. `Status` only reads: it never creates the
migrations table, and a missing table reads as nothing applied.

## Checks after each migration

`WithAfterEach` runs inside every migration's transaction, before it
commits. SQLite does not check foreign keys of existing rows when a table
is rebuilt, so a check there catches a migration that broke them:

```go
sqlmigrate.WithAfterEach(func(ctx context.Context, tx *sql.Tx, m sqlmigrate.Migration) error {
    rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
    if err != nil {
        return err
    }
    defer rows.Close()
    if rows.Next() {
        return errors.New("foreign key violations")
    }
    return rows.Err()
})
```

## Drivers

Each SQL migration runs as one `ExecContext` call inside a transaction.

| Database | Notes |
| -------- | ----- |
| SQLite (`modernc.org/sqlite`, `mattn/go-sqlite3`) | Several statements per file work. DDL is transactional, so a failed migration leaves nothing behind. `PRAGMA foreign_keys` cannot change inside a transaction. |
| PostgreSQL (`pgx` stdlib, `lib/pq`) | Add `WithPlaceholder(func(n int) string { return "$" + strconv.Itoa(n) })`. Several statements per file work. DDL is transactional; `CREATE INDEX CONCURRENTLY` cannot run in a transaction. |
| MySQL (`go-sql-driver/mysql`) | Add `multiStatements=true` to the DSN for files with several statements. DDL commits implicitly: a failed migration can be left half applied and must be cleaned up by hand. |

The migrations table is a SQLite `STRICT` table with `INTEGER` columns by
default. `STRICT` is SQLite syntax and `INTEGER` is only 32 bits on
PostgreSQL and MySQL, so for those pass `WithStrict(false)`: the table is then
created with `BIGINT` columns and no `STRICT`, and `Verify` only checks that
the four columns can be selected.

File names: `<version>_<name>.sql`, and the pair layouts
`<version>_<name>_up.sql` / `_down.sql` and `.up.sql` / `.down.sql` (the
`_up` or `.up` is dropped from the name, down files are skipped). A version
of up to 18 digits is fine, such as a millisecond timestamp
`20260115123045123`.

Apps that keep the table in their own bootstrap SQL can copy the `Schema`
constant (`SchemaFor` for another name) and call `Migrator.Verify` at start:
it fails with `ErrSchema` when the columns differ. `Up` does the same through
`Install` and never writes into a table of another shape.

## Several processes

`Up` does not lock the database. When several replicas start at once, let
one of them migrate (a deploy step, a leader) or hold a lock around `Up`.
On PostgreSQL, take an advisory lock on one connection and migrate on that
same connection, since `*sql.Conn` satisfies `DB`:

```go
conn, err := db.Conn(ctx)
if err != nil {
    return err
}
defer conn.Close()
if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock(4242)"); err != nil {
    return err
}
defer conn.ExecContext(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock(4242)")
_, err = m.Up(ctx, conn)
```

Without a lock, two processes racing on one database cannot both record a
version (it is the primary key): the loser's migration fails and is rolled
back where DDL is transactional, and its next start finds the work done.
