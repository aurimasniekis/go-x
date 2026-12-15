---
title: Open a database
weight: 10
summary: "What Open sets up, every option and its default, choosing a driver, durability, file modes and the lock file."
---

`sqlitedb.Open(ctx, path, opts...)` turns a file path into a ready
`*sqlitedb.DB`. Every service that opens SQLite through it gets the same
journal mode, pragmas and connection layout.

## What Open does

1. Checks the path. SQLite needs a plain file that several connections
   share, so an empty path, `:memory:`, a `file:` URI or a path with `?`
   fails with `ErrInvalidPath`.
2. Creates a missing parent directory and the database file with the file
   mode (`WithFileMode`, default `0600`; the directory gets the matching
   execute bits, `0700`).
3. Takes the lock file when `WithLock` is given.
4. Opens the **writer**: a pool of exactly one connection. It switches the
   database to WAL journal mode (`ErrNotWAL` if SQLite refuses, for
   example on a network file system without shared memory) and sets
   `journal_size_limit`. The auto-vacuum mode is written once, for a new
   (empty) database, before WAL mode.
5. Opens the **readers**: a pool of `WithReaders` connections with
   `query_only` set, so a write through them fails.
6. Sets the file mode on the database, `-wal`, `-shm` and lock files,
   existing ones included.

Every connection, writer and reader, gets these pragmas when it is made:

| Pragma | Value | Option |
| ------ | ----- | ------ |
| `busy_timeout` | 5000 ms | `WithBusyTimeout` |
| `foreign_keys` | `ON` | always |
| `synchronous` | `NORMAL` | `WithSynchronous` |
| `cache_size` | -32768 (32 MiB) | `WithCacheKiB` |
| `temp_store` | `MEMORY` | always |
| `trusted_schema` | `OFF` | always |
| your statements | | `WithPragma` (repeatable) |

The writer also gets `auto_vacuum` (`INCREMENTAL`, `WithAutoVacuum`;
applied only when the database is created), `journal_mode = WAL` and
`journal_size_limit` (64 MiB, `WithJournalSizeLimit`). Readers get
`query_only = ON`.

## Choose a driver

sqlitedb never imports a driver. Register one in your `main` package (and
in tests) with a blank import:

```go
import _ "modernc.org/sqlite" // pure Go, registers "sqlite" (the default)
```

Other database/sql drivers work too, because the pragmas run as statements
on each new connection rather than through driver-specific DSN parameters:

```go
import _ "github.com/mattn/go-sqlite3" // cgo, registers "sqlite3" (so does ncruces/go-sqlite3's `driver` package)

db, err := sqlitedb.Open(ctx, path, sqlitedb.WithDriver("sqlite3"))
```

The driver must accept a plain file path as its data source name.

## Durability

In WAL mode, `synchronous=NORMAL` (the default) never corrupts the
database. A power loss or OS crash can lose the last few committed
transactions, never part of one. The trade-off: `NORMAL` skips the fsync at
each commit, so it is faster; `FULL` is safer on power loss and what most
services use for audit logs, ledgers and credentials, but each commit waits
for an fsync. The default stays NORMAL; opt in with `WithSynchronous`.

```go
db, err := sqlitedb.Open(ctx, path, sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
```

## Busy timeout

`busy_timeout` is how long one statement waits for a lock held by another
connection, usually another process's writer, before SQLite reports
`SQLITE_BUSY`. Inside one process the writer pool already queues writers.
`DB.Tx` retries a busy attempt on top of that (see
[transactions](transactions.md)). `WithBusyTimeout(0)` fails at once, which
is mainly useful in tests.

## One owner per database

`WithLock()` takes an exclusive `flock` on `<path>.lock` and holds it until
`Close`. A second `Open` with `WithLock`, from another process or the same
one, fails with `ErrLocked`:

```go
db, err := sqlitedb.Open(ctx, path, sqlitedb.WithLock())
if errors.Is(err, sqlitedb.ErrLocked) {
    return fmt.Errorf("another instance is running: %w", err)
}
```

The lock is advisory: it stops only openers that ask for it. The lock file
is left in place after `Close`. On platforms without `flock` (Windows),
`WithLock` makes `Open` fail with an error wrapping
`errors.ErrUnsupported`.

## Storage health and maintenance

`db.Health()` returns a sticky storage-health tracker that a readiness check
can read. Write transactions, checkpoints, vacuums and integrity checks feed
it (reads do not, so a successful read never hides a busy writer):

| Error | Effect |
| ----- | ------ |
| `IsFull` (disk full) | degraded; clears only when the space probe commits |
| `IsIO` | degraded; failed after `IOFailThreshold` (3) in a row; a degraded state clears on the next success |
| `IsCorrupt` | failed, and stays failed |
| `IsBusy` | degraded only after `BusyDegradeAfter` (30 s) of continuous busy results |

```go
if !db.Health().AcceptsWrites(ctx) { // runs the space probe while degraded as full
    return errors.New("storage unavailable: " + db.Health().Status().Reason)
}
```

`Degrade(reason)` and `Recover(reason)` let you mark an external condition
(low free space on the volume, say). The probe, `db.ProbeSpace`, commits a
write that allocates 64 KiB and frees it again inside one transaction, so it
succeeds only when the file can grow; nothing stays in the schema.

Maintenance helpers, all on `*DB`:

| Method | What it does |
| ------ | ------------ |
| `QuickCheck(ctx)`, `IntegrityCheck(ctx)` | `PRAGMA quick_check` / `integrity_check` on a reader; an error wrapping `ErrCorrupt` lists the first problems |
| `VerifyPragmas(ctx)` | checks every connection of both pools for WAL, synchronous, foreign keys, trusted schema, busy timeout and query-only; an error wraps `ErrPragma` |
| `Checkpoint(ctx, mode)` | `CheckpointPassive`, `Full`, `Restart` or `Truncate`; the result says whether it was blocked |
| `IncrementalVacuum(ctx, pages)` | returns free pages to the file system (0 = all) |
| `Sizes()` | database and WAL file sizes in bytes, for a metrics gauge |
| `WriterQueue()` | write transactions waiting for the writer, for a gauge |

Run `QuickCheck` at startup and `IntegrityCheck` on a schedule; both can take
long on a big database.

## Closing

`DB.Close` first refuses new transactions (they fail with `ErrClosed`) and
waits up to ten seconds for running ones, then closes the readers, then the
writer, and waits (within the same ten seconds) until every connection is
really closed: a connection still held by unclosed `sql.Rows` stays open
until it is released. Then it releases the lock. If a transaction or a
connection is still in use after the wait, `Close` returns an error wrapping
`ErrCloseTimeout` and keeps the lock until the process exits, so another
owner never opens the database under a live writer. When the last connection to the file closes, SQLite checkpoints the WAL into
the database and removes the `-wal` file. `Close` is safe to call more
than once.
