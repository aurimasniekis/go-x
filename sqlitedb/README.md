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
        "INSERT INTO notes (body, created_us) VALUES (?, ?)", body, tx.NowMicros())
    if err != nil {
        return err
    }
    tx.AfterCommit(func() { events.Publish("note.added") }) // only after the commit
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
attempts per transaction. Times are stored as INTEGER Unix microseconds in
UTC (`Micros`, `FromMicros`, `Tx.NowMicros`).

## Guides

- [Open a database](docs/opening.md): options, pragmas, drivers, file modes,
  the lock file, storage health and maintenance.
- [Transactions](docs/transactions.md): `Tx`, `ReadTx`, busy retries,
  `AfterCommit`, timestamps and observers.
- [Backups](docs/backups.md): `Snapshot` and restoring from it.
- [Testing stores](docs/testing.md): `sqlitetest`, the slow-transaction
  guard, template databases and fault injection.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
