package sqlitedb_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// openDB opens a database in a temp dir with a kv table and closes it at
// cleanup.
func openDB(tb testing.TB, opts ...sqlitedb.Option) *sqlitedb.DB {
	tb.Helper()
	db, err := sqlitedb.Open(tb.Context(), filepath.Join(tb.TempDir(), "test.db"), opts...)
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	createKV(tb, db)
	return db
}

// Open must not fail with SQLITE_BUSY while another connection holds the
// write lock: busy_timeout is set before anything else runs.
func TestOpenWhileWriteLockHeld(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "held.db")
	first, err := sqlitedb.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	held, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- first.Tx(t.Context(), "hold", func(tx *sqlitedb.Tx) error {
			if _, err := tx.ExecContext(t.Context(), "CREATE TABLE held (n INTEGER)"); err != nil {
				return err
			}
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	second, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithBusyTimeout(10*time.Second))
	if err != nil {
		t.Fatalf("second Open while a transaction holds the write lock: %v", err)
	}
	_ = second.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func createKV(tb testing.TB, db *sqlitedb.DB) {
	tb.Helper()
	if _, err := db.Write().ExecContext(tb.Context(),
		"CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v INTEGER NOT NULL)"); err != nil {
		tb.Fatalf("create table: %v", err)
	}
}

func put(ctx context.Context, tx *sqlitedb.Tx, k string, v int) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES (?, ?)", k, v)
	return err
}

func count(ctx context.Context, tb testing.TB, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
},
) int {
	tb.Helper()
	var n int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM kv").Scan(&n); err != nil {
		tb.Fatalf("count: %v", err)
	}
	return n
}

func pragma(tb testing.TB, db *sql.DB, name string) string {
	tb.Helper()
	var v string
	if err := db.QueryRowContext(tb.Context(), "PRAGMA "+name).Scan(&v); err != nil {
		tb.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func TestOpenPragmas(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		opts   []sqlitedb.Option
		writer map[string]string
		reader map[string]string
	}{
		{
			name: "defaults",
			writer: map[string]string{
				"journal_mode": "wal", "synchronous": "1", "foreign_keys": "1", "busy_timeout": "5000",
				"cache_size": "-32768", "auto_vacuum": "2", "journal_size_limit": "67108864",
				"trusted_schema": "0", "temp_store": "2", "query_only": "0",
			},
			reader: map[string]string{
				"journal_mode": "wal", "synchronous": "1", "foreign_keys": "1", "busy_timeout": "5000",
				"query_only": "1", "trusted_schema": "0",
			},
		},
		{
			name: "custom",
			opts: []sqlitedb.Option{
				sqlitedb.WithSynchronous(sqlitedb.SynchronousFull), sqlitedb.WithBusyTimeout(1500 * time.Millisecond),
				sqlitedb.WithCacheKiB(1024), sqlitedb.WithAutoVacuum(sqlitedb.AutoVacuumFull),
				sqlitedb.WithJournalSizeLimit(-5), sqlitedb.WithPragma("PRAGMA cell_size_check = ON"),
			},
			writer: map[string]string{
				"synchronous": "2", "busy_timeout": "1500", "cache_size": "-1024", "auto_vacuum": "1",
				"journal_size_limit": "-1", "cell_size_check": "1",
			},
			reader: map[string]string{"synchronous": "2", "busy_timeout": "1500", "cell_size_check": "1"},
		},
		{
			name:   "no busy timeout, sqlite cache default, extra sync",
			opts:   []sqlitedb.Option{sqlitedb.WithBusyTimeout(-time.Second), sqlitedb.WithCacheKiB(0), sqlitedb.WithSynchronous(sqlitedb.SynchronousExtra)},
			writer: map[string]string{"busy_timeout": "0", "cache_size": "-2000", "synchronous": "3"},
		},
		{
			name:   "auto vacuum none, sync off",
			opts:   []sqlitedb.Option{sqlitedb.WithAutoVacuum(sqlitedb.AutoVacuumNone), sqlitedb.WithSynchronous(sqlitedb.SynchronousOff)},
			writer: map[string]string{"auto_vacuum": "0", "synchronous": "0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t, tt.opts...)
			for k, want := range tt.writer {
				if got := pragma(t, db.Write(), k); got != want {
					t.Errorf("writer %s = %q, want %q", k, got, want)
				}
			}
			for k, want := range tt.reader {
				if got := pragma(t, db.Read(), k); got != want {
					t.Errorf("reader %s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

func TestOpenReaders(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		n    int
		want int
	}{
		{"three", 3, 3},
		{"below one", -2, 1},
		{"default", 0, max(4, runtime.GOMAXPROCS(0))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var opts []sqlitedb.Option
			if tt.n != 0 {
				opts = append(opts, sqlitedb.WithReaders(tt.n))
			}
			db := openDB(t, opts...)
			if got := db.Read().Stats().MaxOpenConnections; got != tt.want {
				t.Errorf("readers = %d, want %d", got, tt.want)
			}
			if got := db.Write().Stats().MaxOpenConnections; got != 1 {
				t.Errorf("writers = %d, want 1", got)
			}
		})
	}
}

func TestOpenErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tests := []struct {
		name string
		path string
		opts []sqlitedb.Option
		want error
	}{
		{"empty path", "", nil, sqlitedb.ErrInvalidPath},
		{"memory", ":memory:", nil, sqlitedb.ErrInvalidPath},
		{"uri", "file:x.db", nil, sqlitedb.ErrInvalidPath},
		{"query", filepath.Join(dir, "x.db?mode=ro"), nil, sqlitedb.ErrInvalidPath},
		{"synchronous", filepath.Join(dir, "a.db"), []sqlitedb.Option{sqlitedb.WithSynchronous("sometimes")}, sqlitedb.ErrInvalidOption},
		{"auto vacuum", filepath.Join(dir, "b.db"), []sqlitedb.Option{sqlitedb.WithAutoVacuum("weekly")}, sqlitedb.ErrInvalidOption},
		{"empty driver", filepath.Join(dir, "c.db"), []sqlitedb.Option{sqlitedb.WithDriver("")}, sqlitedb.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db, err := sqlitedb.Open(t.Context(), tt.path, tt.opts...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Open error = %v, want %v", err, tt.want)
			}
			if db != nil {
				t.Fatal("Open returned a DB with an error")
			}
		})
	}
	t.Run("unknown driver", func(t *testing.T) {
		t.Parallel()
		_, err := sqlitedb.Open(t.Context(), filepath.Join(dir, "d.db"), sqlitedb.WithDriver("no-such-driver"))
		if err == nil || !strings.Contains(err.Error(), "unknown driver") {
			t.Fatalf("Open error = %v, want unknown driver", err)
		}
	})
	t.Run("not a database", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "junk.db")
		if err := os.WriteFile(p, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := sqlitedb.Open(t.Context(), p); err == nil {
			t.Fatal("Open of a non-database file succeeded")
		}
	})
	t.Run("parent is a file", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := sqlitedb.Open(t.Context(), filepath.Join(p, "x.db")); err == nil {
			t.Fatal("Open under a file succeeded")
		}
	})
	t.Run("bad pragma", func(t *testing.T) {
		t.Parallel()
		_, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "x.db"), sqlitedb.WithPragma("PRAGMA nonsense("))
		if err == nil || !strings.Contains(err.Error(), "PRAGMA nonsense(") {
			t.Fatalf("Open error = %v, want the failing pragma", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := sqlitedb.Open(ctx, filepath.Join(t.TempDir(), "x.db")); !errors.Is(err, context.Canceled) {
			t.Fatalf("Open error = %v, want context.Canceled", err)
		}
	})
}

func TestOpenFileMode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not enforced on windows")
	}
	tests := []struct {
		name    string
		mode    fs.FileMode
		want    fs.FileMode
		wantDir fs.FileMode
	}{
		{"default", 0, 0o600, 0o700},
		{"group read", 0o640, 0o640, 0o750},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "data")
			path := filepath.Join(dir, "app.db")
			db, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithFileMode(tt.mode), sqlitedb.WithLock())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			createKV(t, db)
			if db.Path() != path {
				t.Errorf("Path = %q, want %q", db.Path(), path)
			}
			for _, p := range []string{path, path + "-wal", path + "-shm", path + ".lock"} {
				fi, err := os.Stat(p)
				if err != nil {
					t.Fatal(err)
				}
				if got := fi.Mode().Perm(); got != tt.want {
					t.Errorf("%s mode = %o, want %o", filepath.Base(p), got, tt.want)
				}
			}
			fi, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != tt.wantDir {
				t.Errorf("dir mode = %o, want %o", got, tt.wantDir)
			}
		})
	}
	t.Run("existing file tightened", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "old.db")
		if err := os.WriteFile(path, nil, 0o644); err != nil { //nolint:gosec // the test needs a too-open file
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // the test needs a too-open file
			t.Fatal(err)
		}
		db, err := sqlitedb.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Errorf("mode = %o, want 600", got)
		}
	})
}

func TestLock(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no flock")
	}
	path := filepath.Join(t.TempDir(), "locked.db")
	first, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock()); !errors.Is(err, sqlitedb.ErrLocked) {
		t.Fatalf("second Open error = %v, want ErrLocked", err)
	}
	// Without WithLock a second owner is not stopped.
	other, err := sqlitedb.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("unlocked Open: %v", err)
	}
	_ = other.Close()
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	again, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock())
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	_ = again.Close()
}

func TestReadPoolRejectsWrites(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	_, err := db.Read().ExecContext(t.Context(), "INSERT INTO kv (k, v) VALUES ('a', 1)")
	if err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Fatalf("write on reader = %v, want readonly error", err)
	}
}

func TestForeignKeys(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE child (k TEXT NOT NULL REFERENCES kv (k))"); err != nil {
		t.Fatal(err)
	}
	err := db.Tx(ctx, "orphan", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO child (k) VALUES ('missing')")
		return err
	})
	if !sqlitedb.IsConstraint(err) {
		t.Fatalf("orphan insert = %v, want a constraint error", err)
	}
}

func TestClose(t *testing.T) {
	t.Parallel()
	db, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	createKV(t, db)
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := os.Stat(db.Path() + "-wal"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("WAL file after Close: %v, want it removed by the final checkpoint", err)
	}
	err = db.Tx(t.Context(), "late", func(*sqlitedb.Tx) error { return nil })
	if err == nil {
		t.Fatal("Tx after Close succeeded")
	}
}

// Close waits for a running transaction before it releases the lock, and new
// transactions fail with ErrClosed meanwhile.
func TestCloseWaitsForRunningTx(t *testing.T) {
	t.Parallel()
	skipWithoutLock(t)
	path := filepath.Join(t.TempDir(), "close.db")
	db, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock())
	if err != nil {
		t.Fatal(err)
	}
	started, release, txDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		txDone <- db.Tx(t.Context(), "slow", func(tx *sqlitedb.Tx) error {
			close(started)
			<-release
			_, err := tx.ExecContext(t.Context(), "CREATE TABLE late (n INTEGER)")
			return err
		})
	}()
	<-started
	closeDone := make(chan error, 1)
	go func() { closeDone <- db.Close() }()

	// Wait until Close refuses new transactions.
	for {
		err := db.ReadTx(t.Context(), "new", func(*sqlitedb.Tx) error { return nil })
		if errors.Is(err, sqlitedb.ErrClosed) {
			break
		}
		runtime.Gosched()
	}
	if _, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock()); !errors.Is(err, sqlitedb.ErrLocked) {
		t.Fatalf("Open while a transaction runs after Close started = %v, want ErrLocked", err)
	}
	close(release)
	if err := <-txDone; err != nil {
		t.Fatalf("running Tx: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	again, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock())
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	_ = again.Close()
}

// A transaction that never ends (unclosed Rows) makes Close time out and keep
// the lock instead of releasing it under a live writer.
func TestCloseTimeoutKeepsLock(t *testing.T) {
	t.Parallel()
	skipWithoutLock(t)
	path := filepath.Join(t.TempDir(), "stuck.db")
	db, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock())
	if err != nil {
		t.Fatal(err)
	}
	sqlitedb.SetCloseWait(db, 50*time.Millisecond)
	var rows *sql.Rows
	started, txDone := make(chan struct{}), make(chan error, 1)
	go func() {
		txDone <- db.Tx(t.Context(), "leak", func(tx *sqlitedb.Tx) error {
			var err error
			rows, err = tx.QueryContext(t.Context(), "SELECT 1")
			close(started)
			return err
		})
	}()
	<-started
	if err := db.Close(); !errors.Is(err, sqlitedb.ErrCloseTimeout) {
		t.Fatalf("Close with a stuck transaction = %v, want ErrCloseTimeout", err)
	}
	if _, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock()); !errors.Is(err, sqlitedb.ErrLocked) {
		t.Fatalf("Open after a timed-out Close = %v, want ErrLocked", err)
	}
	_ = rows.Close() // let the transaction end
	if err := <-txDone; err != nil {
		t.Fatalf("Tx: %v", err)
	}
}

// A failed locked Open must not change the permissions of a database that
// another owner holds.
func TestOpenLockedKeepsFileMode(t *testing.T) {
	t.Parallel()
	skipWithoutLock(t)
	if runtime.GOOS == "windows" {
		t.Skip("permission bits")
	}
	path := filepath.Join(t.TempDir(), "mode.db")
	first, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock(), sqlitedb.WithFileMode(0o600))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if _, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithLock(), sqlitedb.WithFileMode(0o666)); !errors.Is(err, sqlitedb.ErrLocked) {
		t.Fatalf("second Open = %v, want ErrLocked", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode after failed Open = %v, want 0600", got)
	}
}

func skipWithoutLock(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no flock")
	}
}
