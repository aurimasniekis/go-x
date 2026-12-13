package sqlitedb

import (
	"io/fs"
	"runtime"
	"time"
)

// Synchronous is the value of SQLite's synchronous pragma: how often SQLite
// waits for data to reach the disk. See https://sqlite.org/pragma.html#pragma_synchronous.
type Synchronous string

// Synchronous levels. In WAL mode, [SynchronousNormal] never corrupts the
// database but may lose the last transactions on power loss or an OS crash;
// [SynchronousFull] makes every commit durable at the cost of an fsync per
// commit.
const (
	SynchronousOff    Synchronous = "OFF"
	SynchronousNormal Synchronous = "NORMAL"
	SynchronousFull   Synchronous = "FULL"
	SynchronousExtra  Synchronous = "EXTRA"
)

func (s Synchronous) valid() bool {
	switch s {
	case SynchronousOff, SynchronousNormal, SynchronousFull, SynchronousExtra:
		return true
	default:
		return false
	}
}

// AutoVacuum is the value of SQLite's auto_vacuum pragma. SQLite applies it
// only when the database is created (before its first table); on an existing
// database the stored mode stays until a VACUUM. See
// https://sqlite.org/pragma.html#pragma_auto_vacuum.
type AutoVacuum string

// Auto-vacuum modes.
const (
	AutoVacuumNone        AutoVacuum = "NONE"
	AutoVacuumFull        AutoVacuum = "FULL"
	AutoVacuumIncremental AutoVacuum = "INCREMENTAL"
)

func (a AutoVacuum) valid() bool {
	switch a {
	case AutoVacuumNone, AutoVacuumFull, AutoVacuumIncremental:
		return true
	default:
		return false
	}
}

// Defaults used by [Open] when the matching option is not given.
const (
	// DefaultDriver is the database/sql driver name used by default: the name
	// modernc.org/sqlite registers.
	DefaultDriver = "sqlite"
	// DefaultBusyTimeout is how long a connection waits for a lock before
	// SQLite reports SQLITE_BUSY.
	DefaultBusyTimeout = 5 * time.Second
	// DefaultSynchronous is the synchronous level of every connection.
	DefaultSynchronous = SynchronousNormal
	// DefaultCacheKiB is the page cache size of each connection, in KiB.
	DefaultCacheKiB = 32 * 1024
	// DefaultAutoVacuum is the auto-vacuum mode of a newly created database.
	DefaultAutoVacuum = AutoVacuumIncremental
	// DefaultJournalSizeLimit is the size, in bytes, the WAL file is
	// truncated to after a checkpoint.
	DefaultJournalSizeLimit = 64 << 20
	// DefaultFileMode is the permission of the database, its -wal and -shm
	// files and the lock file.
	DefaultFileMode fs.FileMode = 0o600
	// DefaultMaxAttempts is how many times [DB.Tx] and [DB.ReadTx] run a
	// transaction that fails with SQLITE_BUSY before giving up.
	DefaultMaxAttempts = 5
)

// Option configures [Open].
type Option func(*config)

type config struct {
	driver           string
	readers          int
	busyTimeout      time.Duration
	synchronous      Synchronous
	cacheKiB         int
	autoVacuum       AutoVacuum
	journalSizeLimit int64
	fileMode         fs.FileMode
	lock             bool
	maxAttempts      int
	pragmas          []string
	observers        []func(TxInfo)
	now              func() time.Time
	readObserver     func(query string)
	commitFault      func(name string) error
	busyRetry        func(name string, attempt int, err error)
}

func defaultConfig() config {
	return config{
		driver:           DefaultDriver,
		readers:          max(4, runtime.GOMAXPROCS(0)),
		busyTimeout:      DefaultBusyTimeout,
		synchronous:      DefaultSynchronous,
		cacheKiB:         DefaultCacheKiB,
		autoVacuum:       DefaultAutoVacuum,
		journalSizeLimit: DefaultJournalSizeLimit,
		fileMode:         DefaultFileMode,
		maxAttempts:      DefaultMaxAttempts,
		now:              time.Now,
	}
}

// WithDriver sets the database/sql driver name (default [DefaultDriver]).
// The caller registers the driver, usually with a blank import such as
// `import _ "modernc.org/sqlite"`; mattn/go-sqlite3 and the "driver"
// package of github.com/ncruces/go-sqlite3 register "sqlite3".
// The driver must accept a plain file path as its data source name.
func WithDriver(name string) Option { return func(c *config) { c.driver = name } }

// WithReaders sets the size of the read-only connection pool (default
// max(4, GOMAXPROCS)). Values below 1 use 1.
func WithReaders(n int) Option { return func(c *config) { c.readers = max(1, n) } }

// WithBusyTimeout sets SQLite's busy_timeout on every connection: how long a
// statement waits for a lock before failing with SQLITE_BUSY (default
// [DefaultBusyTimeout]). Zero or a negative value fails at once. The timeout
// is rounded down to whole milliseconds.
func WithBusyTimeout(d time.Duration) Option {
	return func(c *config) { c.busyTimeout = max(0, d) }
}

// WithSynchronous sets the synchronous pragma on every connection (default
// [DefaultSynchronous]). [Open] returns [ErrInvalidOption] for a value that
// is not one of the Synchronous constants.
func WithSynchronous(s Synchronous) Option { return func(c *config) { c.synchronous = s } }

// WithCacheKiB sets the page cache size of each connection in KiB (default
// [DefaultCacheKiB]). Zero or a negative value keeps SQLite's own default.
func WithCacheKiB(n int) Option { return func(c *config) { c.cacheKiB = max(0, n) } }

// WithAutoVacuum sets the auto-vacuum mode written when the database is
// created (default [DefaultAutoVacuum]). [Open] returns [ErrInvalidOption]
// for a value that is not one of the AutoVacuum constants.
func WithAutoVacuum(a AutoVacuum) Option { return func(c *config) { c.autoVacuum = a } }

// WithJournalSizeLimit sets journal_size_limit on the writer: the size in
// bytes the WAL file is truncated to after a checkpoint (default
// [DefaultJournalSizeLimit]). A negative value means no limit.
func WithJournalSizeLimit(n int64) Option {
	return func(c *config) { c.journalSizeLimit = max(-1, n) }
}

// WithFileMode sets the permission bits of the database, its -wal and -shm
// files and the lock file (default [DefaultFileMode]). [Open] applies them to
// existing files too. A missing parent directory is created with the same
// mode plus the matching execute bits. Only the permission bits are used;
// zero keeps the default.
func WithFileMode(mode fs.FileMode) Option {
	return func(c *config) {
		if mode.Perm() != 0 {
			c.fileMode = mode.Perm()
		}
	}
}

// WithLock makes [Open] take an exclusive advisory lock on the file
// "<path>.lock" and hold it until [DB.Close], so that a second process (or a
// second Open in the same process) fails with [ErrLocked] instead of sharing
// the database. Off by default. On platforms without flock, Open fails with
// an error wrapping [errors.ErrUnsupported].
func WithLock() Option { return func(c *config) { c.lock = true } }

// WithMaxAttempts sets how many times [DB.Tx] and [DB.ReadTx] run a
// transaction whose attempt fails with SQLITE_BUSY (default
// [DefaultMaxAttempts]). Values below 1 use 1, which disables the retry.
func WithMaxAttempts(n int) Option { return func(c *config) { c.maxAttempts = max(1, n) } }

// WithPragma adds a statement, such as "PRAGMA mmap_size = 268435456", that
// runs on every new connection after the built-in pragmas. It may be given
// more than once; statements run in order. A failing statement makes the
// connection fail.
func WithPragma(stmt string) Option {
	return func(c *config) { c.pragmas = append(c.pragmas, stmt) }
}

// WithObserver adds a function that receives a [TxInfo] after every
// [DB.Tx] and [DB.ReadTx], successful or not, before AfterCommit hooks run.
// It may be given more than once; observers run in order on the goroutine
// that ran the transaction, so they must be quick and safe for concurrent
// use.
func WithObserver(fn func(TxInfo)) Option {
	return func(c *config) {
		if fn != nil {
			c.observers = append(c.observers, fn)
		}
	}
}

// WithClock sets the clock behind [Tx.Now] and the timestamps of [Health]
// (default time.Now). Transaction times are converted to UTC and truncated to
// microseconds.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithNow is an alias of [WithClock], kept for compatibility.
func WithNow(now func() time.Time) Option { return WithClock(now) }

// WithReadObserver adds a function that receives the SQL text of every
// statement a read transaction ([DB.ReadTx]) runs through its [Tx], before
// it runs. It lets a test check which reads a code path does. Statements run
// directly on [DB.Read] are not reported. It may be given more than once;
// observers run in order on the goroutine that runs the statement and must be
// safe for concurrent use.
func WithReadObserver(fn func(query string)) Option {
	return func(c *config) {
		if fn != nil {
			c.readObserver = chain(c.readObserver, fn)
		}
	}
}

func chain(prev, next func(string)) func(string) {
	if prev == nil {
		return next
	}
	return func(q string) { prev(q); next(q) }
}

// WithCommitFault installs a fault seam for tests: fn runs just before each
// COMMIT of [DB.Tx] and [DB.ReadTx] with the transaction's name, and a non-nil
// error fails that attempt as if COMMIT had returned it (the error is
// wrapped, so an error for which [IsBusy] is true makes the attempt retry).
// Production code should not use it; sqlitetest.CommitFault is the intended
// entry point.
func WithCommitFault(fn func(name string) error) Option {
	return func(c *config) { c.commitFault = fn }
}

// WithBusyRetry installs a seam for tests: fn runs after an attempt failed
// with SQLITE_BUSY and was rolled back, before the backoff and the next
// attempt. attempt is the number of the failed attempt. Production code
// should not use it; sqlitetest.BusyRetry is the intended entry point.
func WithBusyRetry(fn func(name string, attempt int, err error)) Option {
	return func(c *config) { c.busyRetry = fn }
}
