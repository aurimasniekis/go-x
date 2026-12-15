package sqlitedb_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

var notesCols = []sqlitedb.Column{
	{Name: "id", Type: "TEXT", PK: 1},
	{Name: "body", Type: "TEXT", NotNull: true},
	{Name: "created_at", Type: "INTEGER", NotNull: true},
}

const notesDDL = `CREATE TABLE IF NOT EXISTS notes (
	id TEXT PRIMARY KEY,
	body TEXT NOT NULL,
	created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS notes_created ON notes (created_at);`

func TestVerifyTable(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	if err := sqlitedb.VerifyTable(ctx, db.Read(), "notes", notesCols); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Fatalf("missing table: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, notesDDL); err != nil {
		t.Fatal(err)
	}
	if err := sqlitedb.VerifyTable(ctx, db.Read(), "notes", notesCols); err != nil {
		t.Fatalf("matching table: %v", err)
	}
	reordered := []sqlitedb.Column{notesCols[2], notesCols[0], {Name: "body", Type: "text", NotNull: true}}
	if err := sqlitedb.VerifyTable(ctx, db.Read(), "notes", reordered); err != nil {
		t.Fatalf("order and type case must not matter: %v", err)
	}
	tests := []struct {
		name string
		want []sqlitedb.Column
		msg  []string
	}{
		{"missing column", append([]sqlitedb.Column{{Name: "tags", Type: "TEXT"}}, notesCols...), []string{"missing column tags (TEXT)"}},
		{"unexpected column", notesCols[:2], []string{"unexpected column created_at"}},
		{"type", []sqlitedb.Column{notesCols[0], notesCols[1], {Name: "created_at", Type: "BIGINT", NotNull: true}}, []string{"column created_at is INTEGER NOT NULL, want BIGINT NOT NULL"}},
		{"not null", []sqlitedb.Column{notesCols[0], {Name: "body", Type: "TEXT"}, notesCols[2]}, []string{"column body is TEXT NOT NULL, want TEXT"}},
		{"primary key", []sqlitedb.Column{{Name: "id", Type: "TEXT"}, notesCols[1], notesCols[2]}, []string{"column id is TEXT NOT NULL PRIMARY KEY(1), want TEXT"}},
	}
	for _, tt := range tests {
		err := sqlitedb.VerifyTable(ctx, db.Read(), "notes", tt.want)
		if !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
			t.Errorf("%s: %v, want ErrSchemaMismatch", tt.name, err)
			continue
		}
		for _, m := range tt.msg {
			if !strings.Contains(err.Error(), m) {
				t.Errorf("%s: %q does not contain %q", tt.name, err, m)
			}
		}
	}
}

func TestVerifyTableInTx(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	err := db.Tx(ctx, "test.ensure", func(tx *sqlitedb.Tx) error {
		return sqlitedb.EnsureTable(ctx, tx, "notes", notesDDL, notesCols)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReadTx(ctx, "test.verify", func(tx *sqlitedb.Tx) error {
		return sqlitedb.VerifyTable(ctx, tx, "notes", notesCols)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureTable(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	for i := range 2 { // creates, then is idempotent
		if err := sqlitedb.EnsureTable(ctx, db.Write(), "notes", notesDDL, notesCols); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	var idx int
	if err := db.Read().QueryRowContext(ctx, "SELECT count(*) FROM pragma_index_list('notes') WHERE name = 'notes_created'").Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("index created = %d, %v", idx, err)
	}

	// A same-named table with other columns is not silently kept, and the
	// script does not run against it.
	old := sqlitetest.Open(t)
	if _, err := old.Write().ExecContext(ctx, "CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT NOT NULL, created_us INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	err := sqlitedb.EnsureTable(ctx, old.Write(), "notes", notesDDL, notesCols)
	if !errors.Is(err, sqlitedb.ErrSchemaMismatch) || !strings.Contains(err.Error(), "created_us") {
		t.Fatalf("mismatch: %v", err)
	}
	var n int
	if err := old.Read().QueryRowContext(ctx, "SELECT count(*) FROM pragma_index_list('notes') WHERE name = 'notes_created'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("script ran against a mismatching table: n=%d err=%v", n, err)
	}

	// DDL that does not create the table is reported.
	err = sqlitedb.EnsureTable(ctx, db.Write(), "other", "CREATE TABLE IF NOT EXISTS unrelated (x INTEGER)", notesCols)
	if !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Fatalf("ddl without the table: %v", err)
	}
	if err := sqlitedb.EnsureTable(ctx, db.Write(), "bad", "CREATE TABL nope", notesCols); err == nil || !strings.Contains(err.Error(), "create") {
		t.Fatalf("bad ddl: %v", err)
	}
}

func TestNowMillis(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	err := db.Tx(t.Context(), "test.now", func(tx *sqlitedb.Tx) error {
		if got := tx.NowMillis(); got != tx.Now().UnixMilli() || !sqlitedb.FromMillis(got).Equal(tx.Now().Truncate(1e6)) {
			t.Errorf("NowMillis = %d for %v", got, tx.Now())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
