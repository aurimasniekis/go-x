// Package sqlitedb opens SQLite databases the same way everywhere: WAL
// journal, a fixed set of pragmas, one writer connection and a pool of
// read-only connections on the same file, transactions that retry on
// SQLITE_BUSY, consistent snapshots, and an optional lock file.
//
// # Opening
//
// [Open] takes a file path and [Option] values; every default is a Default*
// constant. It works over database/sql with any SQLite driver the caller
// registers (by default the "sqlite" name of modernc.org/sqlite, a pure Go
// driver): the pragmas run on each new connection instead of going through
// the driver's DSN syntax. Defaults: synchronous=NORMAL ([WithSynchronous]
// for FULL), busy_timeout 5s, foreign_keys=ON, a 32 MiB page cache per
// connection, incremental auto-vacuum for new databases, a 64 MiB WAL size
// limit, file mode 0600 and max(4, GOMAXPROCS) readers.
//
// # Reading and writing
//
// [DB.Tx] runs a function in a BEGIN IMMEDIATE transaction on the single
// writer and retries it when SQLite reports SQLITE_BUSY; [DB.ReadTx] runs one
// on the reader pool so that every query sees the same snapshot. Both give the
// function a [Tx], whose query methods match *sql.Tx, a timestamp ([Tx.Now],
// [Tx.NowMillis]) and [Tx.AfterCommit] hooks. [DB.Write] and [DB.Read] expose
// the underlying *sql.DB pools for schema changes and single statements.
// [WithObserver] reports each transaction's attempts, lock hold time and
// result.
//
// The function may run again after a busy rollback, so it must be safe to
// re-run; side effects belong in [Tx.AfterCommit], and [WithMaxAttempts](1)
// disables the retry.
//
// Persisted times are INTEGER Unix milliseconds in UTC: [Millis] and
// [FromMillis] convert (use them instead of the deprecated [Micros] and [FromMicros]).
// [VerifyTable] and [EnsureTable] check a table's columns against an expected
// set, for modules that own tables. [IsBusy], [IsConstraint], [IsFull], [IsIO] and
// [IsCorrupt] classify driver errors.
// [DB.Snapshot] writes a consistent copy of the database with VACUUM INTO.
//
// # Health and maintenance
//
// [DB.Health] is a sticky storage-health tracker for readiness checks: full,
// I/O and corruption errors from write transactions degrade or fail it, and
// [Health.AcceptsWrites] runs a space probe ([DB.ProbeSpace]) before it says
// a full disk has recovered. [DB.QuickCheck], [DB.IntegrityCheck],
// [DB.VerifyPragmas], [DB.Checkpoint], [DB.IncrementalVacuum], [DB.Sizes] and
// [DB.WriterQueue] cover the usual maintenance and metrics needs.
// [WithReadObserver] reports the statements of read transactions.
//
// The sqlitetest subpackage opens throwaway databases in tests, fails a
// test whose write transactions hold the lock for too long, copies a
// database that was migrated once (sqlitetest.Template) and injects commit
// failures and busy retries.
//
// # Concurrency
//
// A [DB] is safe for concurrent use; the zero value is not usable, use
// [Open]. A [Tx] belongs to the function it is passed to and is not safe for
// concurrent use.
package sqlitedb
