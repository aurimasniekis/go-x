# sqlitedb

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sqlitedb.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sqlitedb)

Open SQLite the same way everywhere: WAL, pragmas, a single writer and a read-only pool, busy-retrying transactions, snapshots and a test helper.

sqlitedb sits on top of `database/sql` and any SQLite driver you register
(modernc.org/sqlite, a pure Go driver, by default). It opens one writer
connection whose transactions start with `BEGIN IMMEDIATE` and a pool of
`query_only` readers on the same WAL-mode file, sets the same pragmas on
every connection, and gives you transaction helpers that retry on
`SQLITE_BUSY`, a consistent snapshot for backups, an optional lock file and
a test helper that keeps write transactions short.

## Install

```sh
go get github.com/aurimasniekis/go-x/sqlitedb@latest
go get modernc.org/sqlite@latest # or another database/sql SQLite driver
```

## Usage

```go
import (
    _ "modernc.org/sqlite" // registers the "sqlite" driver

    "github.com/aurimasniekis/go-x/sqlitedb"
)

db, err := sqlitedb.Open(ctx, "data/app.db",
    sqlitedb.WithSynchronous(sqlitedb.SynchronousFull), // default NORMAL
    sqlitedb.WithLock(),                                // one process per database
)
if err != nil {
    return err
}
defer db.Close()

// Write: BEGIN IMMEDIATE on the single writer, retried on SQLITE_BUSY.
err = db.Tx(ctx, "notes.add", func(tx *sqlitedb.Tx) error {
    _, err := tx.ExecContext(ctx,
        "INSERT INTO notes (body, created_at) VALUES (?, ?)", body, tx.NowMillis())
    if err != nil {
        return err
    }
    tx.AfterCommit(func() { events.Publish("note.added") }) // only after the commit, never on a retry
    return nil
})
if sqlitedb.IsConstraint(err) {
    // duplicate key, failed CHECK or FOREIGN KEY
}

// Read: one snapshot for several queries, never blocked by the writer.
err = db.ReadTx(ctx, "notes.list", func(tx *sqlitedb.Tx) error { /* ... */ })

// Back up a consistent, compacted copy while the database stays in use.
err = db.Snapshot(ctx, "backups/app-2026-12-13.db")
```

For timestamped backups with retention, verification and restore, use
[sqlbackup](../sqlbackup), which takes a `*sqlitedb.DB`.

Storage health and maintenance for readiness checks and metrics:

```go
if !db.Health().AcceptsWrites(ctx) { // false after a full disk until a write fits again
    return errors.New("storage unavailable")
}
err = db.QuickCheck(ctx)                                // wraps ErrCorrupt when damaged
_, err = db.Checkpoint(ctx, sqlitedb.CheckpointTruncate) // also IncrementalVacuum, VerifyPragmas
dbBytes, walBytes := db.Sizes()                         // plus db.WriterQueue() for a gauge
```

Driver errors are classified with `IsBusy`, `IsConstraint`, `IsFull`,
`IsIO` and `IsCorrupt`.

In tests, `sqlitetest.Open(t)` opens a fresh database in `t.TempDir()` and
fails the test when a write transaction holds the lock for longer than
100 ms. `sqlitetest.NewTemplate(setup)` runs your migrations once and gives
every test a copy; `CommitFault`, `BusyRetry` and `ReadObserver` inject
commit failures, observe busy retries and record reads.

Defaults (all `Default*` constants): synchronous=NORMAL, busy_timeout 5s,
foreign_keys=ON, 32 MiB page cache per connection, incremental auto-vacuum,
a 64 MiB WAL size limit, file mode 0600, max(4, GOMAXPROCS) readers, 5
attempts per transaction. Times are stored as INTEGER Unix milliseconds in
UTC, in columns named `*_at` (`Millis`, `FromMillis`, `Tx.NowMillis`; the
microsecond forms are no longer preferred).

Transaction bodies must be safe to re-run: when an attempt fails with
`SQLITE_BUSY`, `Tx` rolls it back and runs the function again, up to 5 attempts.
Touch only the database inside the function and put side effects (publishing,
waking a worker, writing a file) in `tx.AfterCommit`, which runs once, after
the commit. `WithMaxAttempts(1)` disables the retry.

Durability: `synchronous=NORMAL` (the default) never corrupts a WAL database
but can lose the last few commits on power loss; `WithSynchronous(SynchronousFull)`
makes every commit survive power loss at the cost of an fsync per commit. Use
FULL for audit logs, ledgers and credentials.

### Table checks for store modules

Modules that own tables (`auth/sqlstore`, `changefeed`, `outbox`, ...) check
the columns of an existing table with `VerifyTable` and create-and-check with
`EnsureTable`; both report problems as `ErrTableMissing` or
`ErrSchemaMismatch` with every difference in the message:

```go
cols := []sqlitedb.Column{
    {Name: "id", Type: "TEXT", PK: 1},
    {Name: "created_at", Type: "INTEGER", NotNull: true},
}
err := db.Tx(ctx, "jobs.install", func(tx *sqlitedb.Tx) error {
    return sqlitedb.EnsureTable(ctx, tx, "jobs", ddl, cols) // fails on a same-named table with other columns
})
err = sqlitedb.VerifyTable(ctx, db.Read(), "jobs", cols) // for apps that copied the SQL into their migrations
```

## Guides

- [Open a database](docs/opening.md): options, pragmas, drivers, file modes,
  the lock file, storage health and maintenance.
- [Transactions](docs/transactions.md): `Tx`, `ReadTx`, busy retries,
  `AfterCommit`, timestamps and observers.
- [Table checks](docs/schema.md): `VerifyTable` and `EnsureTable` for modules
  that own tables.
- [Backups](docs/backups.md): `Snapshot`, keeping several backups with
  [sqlbackup](../sqlbackup), and restoring.
- [Testing stores](docs/testing.md): `sqlitetest`, the slow-transaction
  guard, template databases and fault injection.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
