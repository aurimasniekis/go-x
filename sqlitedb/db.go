package sqlitedb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DB is an open SQLite database with a single-connection writer pool and a
// read-only reader pool on the same file. Create it with [Open]; the zero
// value is not usable.
//
// DB is safe for concurrent use by multiple goroutines. Write transactions
// queue for the one writer connection; read transactions run in parallel on
// the readers and, thanks to WAL, never wait for the writer.
type DB struct {
	path      string
	cfg       config
	write     *sql.DB
	read      *sql.DB
	snapshot  *connector
	lock      *fileLock
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error

	// Test seams, set only by export_test.go.
	beforeCommit func(name string) error
	onRetry      func(name string, attempt int, err error)
	sleep        func(ctx context.Context, d time.Duration) error
}

// Open opens (creating if needed) the SQLite database at path and returns it
// ready for use. It
//
//   - creates a missing parent directory and the database file with the
//     configured file mode ([WithFileMode]),
//   - takes the lock file when [WithLock] is given,
//   - opens one writer connection whose transactions start with
//     BEGIN IMMEDIATE, switching the database to WAL journal mode,
//   - opens a pool of readers with query_only set ([WithReaders]),
//   - sets busy_timeout, foreign_keys=ON, synchronous, cache_size,
//     temp_store=MEMORY and trusted_schema=OFF on every connection, plus
//     auto_vacuum (for new databases) and journal_size_limit on the writer.
//
// The pragmas run when each connection is made, not through the data source
// name, so any database/sql SQLite driver works ([WithDriver]); the caller
// registers it.
//
// Open returns [ErrInvalidPath] for a path it cannot share between
// connections, [ErrInvalidOption] for an invalid option value, [ErrLocked]
// when the lock is held elsewhere, [ErrNotWAL] when WAL mode is refused, and
// a wrapped driver or file system error otherwise. Close the DB when done.
func Open(ctx context.Context, path string, opts ...Option) (*DB, error) {
	cfg := defaultConfig()
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	abs, err := cleanPath(path)
	if err != nil {
		return nil, err
	}
	probe, err := sql.Open(cfg.driver, "")
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: %w", err)
	}
	drv := probe.Driver()
	_ = probe.Close()

	if err := prepareFiles(abs, cfg.fileMode); err != nil {
		return nil, err
	}
	db := &DB{path: abs, cfg: cfg, sleep: sleepCtx}
	if cfg.lock {
		if db.lock, err = acquireLock(abs+".lock", cfg.fileMode); err != nil {
			return nil, err
		}
	}
	if err := db.open(ctx, drv); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) open(ctx context.Context, drv driver.Driver) error {
	base, err := baseConnector(drv, db.path)
	if err != nil {
		return err
	}
	common := db.cfg.commonPragmas()
	// busy_timeout comes first in common, so every later statement waits
	// for a lock instead of failing at once.
	writer := &connector{base: base, pragmas: slices.Concat(common, db.cfg.writerPragmas(), db.cfg.pragmas)}
	reader := &connector{base: base, pragmas: slices.Concat(common, []string{"PRAGMA query_only = ON"}, db.cfg.pragmas)}
	db.snapshot = &connector{base: base, pragmas: slices.Concat(common, db.cfg.pragmas)}

	db.write = sql.OpenDB(writer)
	db.write.SetMaxOpenConns(1)
	db.write.SetMaxIdleConns(1)
	db.write.SetConnMaxLifetime(0)
	db.write.SetConnMaxIdleTime(0)
	// auto_vacuum only takes effect on a database without pages, so it is
	// set once, here, before WAL mode writes the first page.
	var pages int64
	if err := db.write.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return fmt.Errorf("sqlitedb: open %s: %w", db.path, err)
	}
	if pages == 0 {
		if _, err := db.write.ExecContext(ctx, "PRAGMA auto_vacuum = "+string(db.cfg.autoVacuum)); err != nil {
			return fmt.Errorf("sqlitedb: open %s: %w", db.path, err)
		}
	}
	var mode string
	if err := db.write.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
		return fmt.Errorf("sqlitedb: open %s: %w", db.path, err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("%w: %q", ErrNotWAL, mode)
	}

	db.read = sql.OpenDB(reader)
	db.read.SetMaxOpenConns(db.cfg.readers)
	db.read.SetMaxIdleConns(db.cfg.readers)
	if err := db.read.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlitedb: open readers: %w", err)
	}
	return chmodFiles(db.path, db.cfg.fileMode)
}

// Write returns the writer pool: one connection, whose transactions started
// with BeginTx take the write lock up front only when the driver does so.
// Prefer [DB.Tx], which always starts with BEGIN IMMEDIATE and retries on
// SQLITE_BUSY. Use Write directly for statements outside a transaction, such
// as schema migrations or "PRAGMA incremental_vacuum". Do not close it.
func (db *DB) Write() *sql.DB { return db.write }

// Read returns the read-only reader pool. Statements that write fail with
// SQLite's "attempt to write a readonly database". Each statement sees the
// latest committed data; use [DB.ReadTx] for several statements that must
// see the same snapshot. Do not close it.
func (db *DB) Read() *sql.DB { return db.read }

// Path returns the absolute path of the database file.
func (db *DB) Path() string { return db.path }

// Close closes both pools, which checkpoints the WAL when the last connection
// to the file closes, and releases the lock. It returns the joined errors of
// those steps. Close is idempotent: later calls return the first result.
// Transactions still running fail once their connection is gone.
func (db *DB) Close() error {
	db.closeOnce.Do(func() {
		db.closed.Store(true)
		var errs []error
		if db.read != nil {
			errs = append(errs, db.read.Close())
		}
		if db.write != nil {
			errs = append(errs, db.write.Close())
		}
		if db.lock != nil {
			errs = append(errs, db.lock.release())
		}
		db.closeErr = errors.Join(errs...)
	})
	return db.closeErr
}

func (c *config) validate() error {
	if !c.synchronous.valid() {
		return fmt.Errorf("%w: synchronous %q", ErrInvalidOption, c.synchronous)
	}
	if !c.autoVacuum.valid() {
		return fmt.Errorf("%w: auto_vacuum %q", ErrInvalidOption, c.autoVacuum)
	}
	if c.driver == "" {
		return fmt.Errorf("%w: empty driver name", ErrInvalidOption)
	}
	return nil
}

func (c *config) commonPragmas() []string {
	p := []string{
		"PRAGMA busy_timeout = " + strconv.FormatInt(c.busyTimeout.Milliseconds(), 10),
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = " + string(c.synchronous),
		"PRAGMA temp_store = MEMORY",
		"PRAGMA trusted_schema = OFF",
	}
	if c.cacheKiB > 0 {
		p = append(p, "PRAGMA cache_size = -"+strconv.Itoa(c.cacheKiB))
	}
	return p
}

func (c *config) writerPragmas() []string {
	return []string{
		"PRAGMA journal_size_limit = " + strconv.FormatInt(c.journalSizeLimit, 10),
	}
}

func cleanPath(path string) (string, error) {
	switch {
	case path == "", strings.HasPrefix(path, ":"), strings.HasPrefix(path, "file:"), strings.Contains(path, "?"):
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("sqlitedb: %w", err)
	}
	return abs, nil
}

// dirMode adds the execute bit wherever mode has the read bit: 0600 -> 0700,
// 0640 -> 0750.
func dirMode(mode fs.FileMode) fs.FileMode {
	return mode | (mode&0o444)>>2
}

// prepareFiles creates the parent directory and the database file with mode,
// so that SQLite, which gives -wal and -shm the database's mode, never
// creates them more open than asked.
func prepareFiles(path string, mode fs.FileMode) error {
	if err := makeDir(filepath.Dir(path), mode); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, mode)
	if err != nil {
		return fmt.Errorf("sqlitedb: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("sqlitedb: %w", err)
	}
	return chmodFiles(path, mode)
}

// makeDir creates dir, if missing, with dirMode(mode) regardless of the
// umask. Missing ancestors get the same mode, minus the umask.
func makeDir(dir string, mode fs.FileMode) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, dirMode(mode)); err != nil {
		return fmt.Errorf("sqlitedb: %w", err)
	}
	if err := os.Chmod(dir, dirMode(mode)); err != nil {
		return fmt.Errorf("sqlitedb: %w", err)
	}
	return nil
}

// chmodFiles sets mode on the database files that exist.
func chmodFiles(path string, mode fs.FileMode) error {
	for _, p := range []string{path, path + "-wal", path + "-shm", path + ".lock"} {
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("sqlitedb: %w", err)
		}
		if fi.Mode().Perm() == mode {
			continue
		}
		if err := os.Chmod(p, mode); err != nil {
			return fmt.Errorf("sqlitedb: %w", err)
		}
	}
	return nil
}
