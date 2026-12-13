package sqlitetest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// seeded builds a template that counts how often it ran its setup.
func seeded(runs *atomic.Int32) *sqlitetest.Template {
	return sqlitetest.NewTemplate(func(ctx context.Context, db *sqlitedb.DB) error {
		runs.Add(1)
		return db.Tx(ctx, "migrate", func(tx *sqlitedb.Tx) error {
			for _, q := range []string{
				"CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL)",
				"INSERT INTO notes (body) VALUES ('seed')",
			} {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// Parallel tests share one migrated database: the setup runs once and every
// test gets its own writable copy.
func TestTemplateRunsSetupOnce(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	tpl := seeded(&runs)
	if got := tpl.Builds(); got != 0 {
		t.Fatalf("Builds before use = %d", got)
	}
	for _, name := range []string{"a", "b", "c", "d"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := tpl.Open(t)
			ctx := t.Context()
			var n int
			if err := db.Read().QueryRowContext(ctx, "SELECT count(*) FROM notes").Scan(&n); err != nil || n != 1 {
				t.Fatalf("seed rows = %d, err %v", n, err)
			}
			// Writes stay in this test's copy.
			err := db.Tx(ctx, "add", func(tx *sqlitedb.Tx) error {
				_, err := tx.ExecContext(ctx, "INSERT INTO notes (body) VALUES (?)", name)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Read().QueryRowContext(ctx, "SELECT count(*) FROM notes").Scan(&n); err != nil || n != 2 {
				t.Errorf("rows after insert = %d, err %v", n, err)
			}
		})
	}
	t.Cleanup(func() {
		if runs.Load() != 1 || tpl.Builds() != 1 {
			t.Errorf("setup ran %d times, Builds = %d, want 1 and 1", runs.Load(), tpl.Builds())
		}
	})
}

func TestTemplateSeed(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	tpl := seeded(&runs)
	path := filepath.Join(t.TempDir(), "sub", "app.db")
	tpl.Seed(t, path)
	fi, err := os.Stat(path)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("seeded file: %v, %v", fi, err)
	}
	// A second Seed leaves an existing database alone.
	db, err := sqlitedb.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), "INSERT INTO notes (body) VALUES ('mine')"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	tpl.Seed(t, path)
	db, err = sqlitedb.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM notes").Scan(&n); err != nil || n != 2 {
		t.Errorf("rows = %d, err %v, want the existing database kept", n, err)
	}
	if runs.Load() != 1 {
		t.Errorf("setup ran %d times", runs.Load())
	}
}

func TestTemplateNilSetup(t *testing.T) {
	t.Parallel()
	db := sqlitetest.NewTemplate(nil).Open(t)
	if err := db.QuickCheck(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateSetupFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tpl := sqlitetest.NewTemplate(func(context.Context, *sqlitedb.DB) error { return boom })
	rec := &recorder{TB: t}
	func() {
		defer func() {
			if p := recover(); p != rec {
				panic(p)
			}
		}()
		tpl.Open(rec)
	}()
	if !strings.Contains(rec.fatal, "boom") {
		t.Errorf("Fatalf message = %q", rec.fatal)
	}
	// The failure is kept, not retried.
	func() {
		defer func() { _ = recover() }()
		tpl.Seed(&recorder{TB: t}, filepath.Join(t.TempDir(), "x.db"))
	}()
	if tpl.Builds() != 1 {
		t.Errorf("Builds = %d, want 1", tpl.Builds())
	}
}

func TestTemplateBadOptions(t *testing.T) {
	t.Parallel()
	tpl := sqlitetest.NewTemplate(nil, sqlitedb.WithSynchronous("bogus"))
	rec := &recorder{TB: t}
	func() {
		defer func() {
			if p := recover(); p != rec {
				panic(p)
			}
		}()
		tpl.Open(rec)
	}()
	if !strings.Contains(rec.fatal, "invalid option") {
		t.Errorf("Fatalf message = %q", rec.fatal)
	}
}

func TestSeedStatError(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{TB: t}
	func() {
		defer func() { _ = recover() }()
		// A path below a regular file cannot be inspected.
		sqlitetest.NewTemplate(nil).Seed(rec, filepath.Join(file, "x.db"))
	}()
	if rec.fatal == "" {
		t.Error("Seed below a regular file did not fail")
	}
}
