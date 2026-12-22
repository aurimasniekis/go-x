package sqlbackup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/sqlbackup"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlmigrate"
)

var start = time.Date(2026, 1, 2, 3, 4, 5, 6e6, time.UTC)

// clock is a settable time source; tests move it by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newManager(tb testing.TB, opts ...sqlbackup.Option) *sqlbackup.Manager {
	tb.Helper()
	m, err := sqlbackup.New(append([]sqlbackup.Option{sqlbackup.WithClock((&clock{t: start}).now)}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

// openDB opens the database at path and closes it with the test.
func openDB(tb testing.TB, path string, opts ...sqlitedb.Option) *sqlitedb.DB {
	tb.Helper()
	db, err := sqlitedb.Open(tb.Context(), path, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(tb testing.TB, db *sqlitedb.DB, query string, args ...any) {
	tb.Helper()
	if _, err := db.Write().ExecContext(tb.Context(), query, args...); err != nil {
		tb.Fatal(err)
	}
}

// newNotes makes a migrated database holding the given notes.
func newNotes(tb testing.TB, path string, notes ...string) *sqlitedb.DB {
	tb.Helper()
	db := openDB(tb, path)
	migrator, err := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, Name: "notes", SQL: "CREATE TABLE notes (body TEXT NOT NULL)"},
		{Version: 2, Name: "index", SQL: "CREATE INDEX notes_body ON notes (body)"},
	})
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := migrator.Up(tb.Context(), db.Write()); err != nil {
		tb.Fatal(err)
	}
	for _, n := range notes {
		exec(tb, db, "INSERT INTO notes (body) VALUES (?)", n)
	}
	return db
}

// notes reads the notes of the database at path through a fresh connection.
func notes(tb testing.TB, path string) []string {
	tb.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(context.WithoutCancel(tb.Context()), "SELECT body FROM notes ORDER BY rowid")
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			tb.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		tb.Fatal(err)
	}
	return out
}

// backupOf creates a database with notes and returns a backup of it.
func backupOf(tb testing.TB, m *sqlbackup.Manager, body ...string) string {
	tb.Helper()
	dir := tb.TempDir()
	db := newNotes(tb, filepath.Join(dir, "app.db"), body...)
	dst := filepath.Join(dir, "copy.db")
	if _, err := m.Create(tb.Context(), db, dst, nil); err != nil {
		tb.Fatal(err)
	}
	return dst
}

func read(tb testing.TB, path string) []byte {
	tb.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

func put(tb testing.TB, path string, data []byte) {
	tb.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		tb.Fatal(err)
	}
}

func list(tb testing.TB, dir string) []string {
	tb.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		tb.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
