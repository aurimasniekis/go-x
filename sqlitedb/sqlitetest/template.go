package sqlitetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Template is a database that is created and set up once, then copied for
// every test. Setting up a schema (migrations, seed rows) is the slowest part
// of most store tests, especially under the race detector; copying one file
// is cheap, and each copy is identical to a fresh install.
//
// Declare one Template per test package, for example in a package-level
// variable of a _test.go file, and open databases from it with
// [Template.Open] or [Template.Seed]. The template is built lazily by the
// first call and the result, or its error, is kept for the others. A Template
// is safe for concurrent use, so parallel tests may share it; the zero value
// is not usable, use [NewTemplate].
type Template struct {
	setup  func(context.Context, *sqlitedb.DB) error
	opts   []sqlitedb.Option
	once   sync.Once
	data   []byte
	err    error
	builds atomic.Int32
}

// NewTemplate returns a template whose database is opened with opts and set
// up by setup, typically running the migrations and inserting seed rows
// through the DB (setup may be nil for an empty database). setup runs once,
// whatever the number of tests. Settings that SQLite stores in the file, such
// as auto-vacuum mode, come from opts of the template; options of a test
// that opens a copy only affect its connections.
func NewTemplate(setup func(ctx context.Context, db *sqlitedb.DB) error, opts ...sqlitedb.Option) *Template {
	return &Template{setup: setup, opts: opts}
}

// Builds returns how many times the template database was built: 0 before
// first use, then 1. A test can assert it to prove that setup was not
// repeated.
func (t *Template) Builds() int { return int(t.builds.Load()) }

// Seed writes a copy of the template database to path unless a file already
// exists there, creating missing parent directories, so that opening path
// with [sqlitedb.Open] finds the schema in place. The copy is flushed to disk
// before Seed returns. It calls tb.Fatalf when the template cannot be built or
// the copy cannot be written.
func (t *Template) Seed(tb testing.TB, path string) {
	tb.Helper()
	if _, err := os.Lstat(path); err == nil {
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		tb.Fatalf("sqlitetest: seed: %v", err)
	}
	data, err := t.build(tb.Context())
	if err != nil {
		tb.Fatalf("sqlitetest: seed: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		tb.Fatalf("sqlitetest: seed: %v", err)
	}
	if err := writeSynced(path, data); err != nil {
		tb.Fatalf("sqlitetest: seed: %v", err)
	}
}

// Open is [Open] with a database that starts as a copy of the template. The
// guard and the options work as for [Open].
func (t *Template) Open(tb testing.TB, opts ...Option) *sqlitedb.DB {
	tb.Helper()
	return open(tb, t, opts)
}

// build creates the template database once and returns its bytes. The
// database is closed before it is read, which checkpoints and removes the
// WAL, so the main file is complete.
func (t *Template) build(ctx context.Context) ([]byte, error) {
	t.once.Do(func() {
		t.builds.Add(1)
		t.data, t.err = t.create(ctx)
	})
	return t.data, t.err
}

func (t *Template) create(ctx context.Context) ([]byte, error) {
	dir, err := os.MkdirTemp("", "sqlitetest-template-")
	if err != nil {
		return nil, fmt.Errorf("build template: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "template.db")
	db, err := sqlitedb.Open(ctx, path, t.opts...)
	if err != nil {
		return nil, fmt.Errorf("build template: %w", err)
	}
	if t.setup != nil {
		if err := t.setup(ctx, db); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("build template: setup: %w", err)
		}
	}
	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("build template: close: %w", err)
	}
	if _, err := os.Lstat(path + "-wal"); err == nil {
		return nil, errWALLeft
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("build template: %w", err)
	}
	return data, nil
}

var errWALLeft = errors.New("build template: WAL left behind after close")

// writeSynced writes the copy and flushes it and its directory entry to
// disk. Left dirty in the page cache, it would be flushed by the first
// commit of the database, while that transaction holds the write lock.
func writeSynced(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller's message
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if _, err := f.Write(data); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller's message
	}
	if err := f.Sync(); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller's message
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller's message
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	return d.Sync() //nolint:wrapcheck // wrapped by the caller's message
}
