package memory_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestSQLSchemaIsStrictMilliseconds(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	s := sqlOver(t, db.Write())
	if err := s.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTables(t.Context()); err != nil {
		t.Fatalf("second CreateTables: %v", err)
	}
	if got := strings.Join(s.Schema(), ";"); !strings.Contains(got, ") STRICT") || strings.Contains(got, "BIGINT") {
		t.Fatalf("schema = %s", got)
	}
	// STRICT rejects text in an INTEGER column.
	if _, err := db.Write().ExecContext(t.Context(), "INSERT INTO memory_blobs (scope, sum, data, touched_at) VALUES ('a', 'b', x'00', 'soon')"); err == nil {
		t.Fatal("STRICT table accepted text in touched_at")
	}
	var sm [32]byte
	if err := s.Put(t.Context(), demo, sm, nil); err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(1_700_000_000_123).Add(456 * time.Microsecond)
	if err := s.Touch(t.Context(), demo, sm, at); err != nil {
		t.Fatal(err)
	}
	var got int64
	if err := db.Write().QueryRowContext(t.Context(), "SELECT touched_at FROM memory_blobs").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 1_700_000_000_123 {
		t.Fatalf("touched_at = %d, want milliseconds", got)
	}
}

func TestSQLVerifyAndMismatch(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	s := sqlOver(t, db.Write())
	if err := s.Verify(t.Context()); !errors.Is(err, memory.ErrSchemaMismatch) {
		t.Fatalf("Verify without tables = %v", err)
	}
	// A table from the nanosecond era: same name, other columns.
	for _, q := range []string{
		"CREATE TABLE memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, touched BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum))",
		"CREATE TABLE memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL)",
	} {
		if _, err := db.Write().ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	err := s.CreateTables(t.Context())
	if !errors.Is(err, memory.ErrSchemaMismatch) || !strings.Contains(err.Error(), "memory_blobs") {
		t.Fatalf("CreateTables over old table = %v", err)
	}
	// The documented migration makes it pass.
	for _, q := range []string{
		"ALTER TABLE memory_blobs RENAME COLUMN touched TO touched_at",
		"UPDATE memory_blobs SET touched_at = touched_at / 1000000",
	} {
		if _, err := db.Write().ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Verify(t.Context()); err != nil {
		t.Fatalf("Verify after migration: %v", err)
	}
}

func TestSQLCustomPrefixTables(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	s, err := memory.NewSQL(db.Write(), memory.WithSQLTablePrefix("notes_"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Write().QueryRowContext(t.Context(), "SELECT count(*) FROM notes_blobs, notes_heads").Scan(&n); err != nil {
		t.Fatal(err)
	}
}
