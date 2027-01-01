package revisions_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestInstallAndVerify(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	if err := revisions.Verify(ctx, db); !errors.Is(err, revisions.ErrTableMissing) {
		t.Fatalf("before install: %v", err)
	}
	for range 2 {
		if err := revisions.Install(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	if err := revisions.Verify(ctx, db); err != nil {
		t.Fatal(err)
	}
}

// Custom names may contain the default ones.
func TestCustomTables(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	opt := revisions.WithTables(revisions.Tables{Revisions: "app_revision_heads", Heads: "app_revisions"})
	sql, err := revisions.SchemaFor(opt)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, sql)
	if err := revisions.Verify(ctx, db, opt); err != nil {
		t.Fatal(err)
	}
	if err := revisions.Verify(ctx, db); !errors.Is(err, revisions.ErrTableMissing) {
		t.Fatalf("default names: %v", err)
	}
	s, err := revisions.New(db, opt)
	if err != nil {
		t.Fatal(err)
	}
	add(t, s, "a", "v1")
	add(t, s, "a", "v2")
	activate(t, s, "a", 2, 0)
	if _, err := s.Prune(ctx, "a", 1); err != nil {
		t.Fatal(err)
	}
	if rs, err := s.List(ctx, "a", revisions.ListOptions{}); len(rs) != 1 || err != nil {
		t.Fatalf("List = %v, %v", rs, err)
	}
	wantActive(t, s, "a", 2, 1)
}

func TestSchemaMismatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, ddl string }{
		{"other columns", "CREATE TABLE revision_heads (name TEXT PRIMARY KEY) STRICT"},
		{"not strict", "CREATE TABLE revision_heads (name TEXT NOT NULL PRIMARY KEY, latest INTEGER NOT NULL, " +
			"active INTEGER, sequence INTEGER NOT NULL, activated_at INTEGER)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitetest.Open(t)
			exec(t, db, c.ddl)
			if err := revisions.Install(t.Context(), db); !errors.Is(err, revisions.ErrSchemaMismatch) {
				t.Fatalf("Install: %v", err)
			}
			// Nothing was created.
			var n int
			err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name = 'revisions'").Scan(&n)
			if err != nil || n != 0 {
				t.Fatalf("revisions tables = %d, %v", n, err)
			}
			exec(t, db, "CREATE TABLE revisions (name TEXT NOT NULL, number INTEGER NOT NULL, digest TEXT NOT NULL, "+
				"content BLOB NOT NULL, author TEXT NOT NULL, note TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (name, number)) STRICT")
			if err := revisions.Verify(t.Context(), db); !errors.Is(err, revisions.ErrSchemaMismatch) {
				t.Fatalf("Verify: %v", err)
			}
		})
	}
}
