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
transactions, never part of one. Use `SynchronousFull` where every commit
must survive power loss (audit logs, ledgers, credentials); each commit then
waits for an fsync.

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

## Closing

`DB.Close` first refuses new transactions (they fail with `ErrClosed`) and
waits up to ten seconds for running ones, then closes the readers, then the
writer, then releases the lock. If a transaction is still running after the
wait, `Close` returns an error and keeps the lock until the process exits,
so another owner never opens the database under a live writer. When the last connection to the file closes, SQLite checkpoints the WAL into
the database and removes the `-wal` file. `Close` is safe to call more
than once.
