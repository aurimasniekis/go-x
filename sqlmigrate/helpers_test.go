package sqlmigrate_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// openDB opens a fresh SQLite database file in a temporary directory.
func openDB(tb testing.TB) *sql.DB {
	tb.Helper()
	db, err := sql.Open("sqlite", filepath.Join(tb.TempDir(), "test.db"))
	if err != nil {
		tb.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	tb.Cleanup(func() { _ = db.Close() })
	return db
}

// mustNew builds a Migrator or fails the test.
func mustNew(tb testing.TB, migs []sqlmigrate.Migration, opts ...sqlmigrate.Option) *sqlmigrate.Migrator {
	tb.Helper()
	m, err := sqlmigrate.New(migs, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

// mustUp applies migs to db or fails the test.
func mustUp(tb testing.TB, db sqlmigrate.DB, migs []sqlmigrate.Migration, opts ...sqlmigrate.Option) sqlmigrate.Result {
	tb.Helper()
	res, err := mustNew(tb, migs, opts...).Up(tb.Context(), db)
	if err != nil {
		tb.Fatal(err)
	}
	return res
}

// tableExists reports whether the named table exists.
func tableExists(tb testing.TB, db *sql.DB, name string) bool {
	tb.Helper()
	var n int
	err := db.QueryRowContext(tb.Context(), "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name).Scan(&n)
	if err != nil {
		tb.Fatal(err)
	}
	return n == 1
}

// base is a three-step schema used by most tests.
func base() []sqlmigrate.Migration {
	return []sqlmigrate.Migration{
		{Version: 1, Name: "create_users", SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);"},
		{Version: 2, Name: "create_notes", SQL: "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT);"},
		{Version: 3, Name: "index_email", SQL: "CREATE UNIQUE INDEX users_email ON users (email);"},
	}
}

// faultDB wraps a DB and fails chosen operations.
type faultDB struct {
	sqlmigrate.DB

	failBegin bool
	failQuery bool
}

var errFault = errors.New("injected fault")

func (f *faultDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	if f.failBegin {
		return nil, errFault
	}
	return f.DB.BeginTx(ctx, opts)
}

func (f *faultDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if f.failQuery {
		return nil, errFault
	}
	return f.DB.QueryContext(ctx, query, args...)
}
