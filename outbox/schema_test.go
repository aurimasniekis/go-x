package outbox_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestInstallAndVerify(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	if err := outbox.Verify(ctx, db.Read()); !errors.Is(err, outbox.ErrTableMissing) {
		t.Fatalf("Verify before install = %v, want ErrTableMissing", err)
	}
	for range 2 { // idempotent
		if err := outbox.Install(ctx, db.Write()); err != nil {
			t.Fatalf("Install: %v", err)
		}
	}
	if err := outbox.Verify(ctx, db.Read()); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	// The Schema constant on its own produces a table Verify accepts.
	db2 := sqlitetest.Open(t)
	if _, err := db2.Write().ExecContext(ctx, outbox.Schema); err != nil {
		t.Fatal(err)
	}
	if err := outbox.Verify(ctx, db2.Read()); err != nil {
		t.Fatalf("Verify after Schema: %v", err)
	}
}

func TestInstallRefusesOldTables(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ddl  string
	}{
		{"other columns", "CREATE TABLE event_outbox (id TEXT PRIMARY KEY, subject TEXT) STRICT"},
		{"not strict", strings.Replace(outbox.Schema, ") STRICT;", ");", 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitetest.Open(t)
			if _, err := db.Write().ExecContext(t.Context(), tt.ddl); err != nil {
				t.Fatal(err)
			}
			if err := outbox.Install(t.Context(), db.Write()); !errors.Is(err, outbox.ErrSchemaMismatch) {
				t.Fatalf("Install = %v, want ErrSchemaMismatch", err)
			}
			if err := outbox.Verify(t.Context(), db.Read()); !errors.Is(err, outbox.ErrSchemaMismatch) {
				t.Fatalf("Verify = %v, want ErrSchemaMismatch", err)
			}
		})
	}
}

func TestCustomTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := newEnv(t)
	const name = "billing_outbox"
	if err := outbox.Table(name).Install(ctx, e.db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := outbox.Table(name).Verify(ctx, e.db.Read()); err != nil {
		t.Fatal(err)
	}
	ddl, err := outbox.SchemaFor(name)
	if err != nil || strings.Contains(ddl, "event_outbox") || !strings.Contains(ddl, name+"_pending") {
		t.Fatalf("SchemaFor = %v, %v", ddl, err)
	}
	r := e.relay(t, outbox.WithRelayTable(name))
	err = e.db.Tx(ctx, "enqueue", func(tx *sqlitedb.Tx) error {
		_, err := outbox.Enqueue(ctx, tx, msg("c1"), outbox.WithTable(name))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.db.Read().QueryRowContext(ctx, "SELECT COUNT(*) FROM event_outbox").Scan(&n); err != nil || n != 0 {
		t.Fatalf("default table rows = %d, %v; want 0", n, err)
	}
	if pub, _, err := r.Once(ctx); err != nil || pub != 1 {
		t.Fatalf("Once = %d, %v", pub, err)
	}
	if st, err := r.Status(ctx); err != nil || st.Published != 1 {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if _, err := r.Purge(ctx, 0); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidTableNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "a b", "x;DROP TABLE y", "1abc", "a-b"} {
		if _, err := outbox.SchemaFor(name); !errors.Is(err, outbox.ErrInvalid) {
			t.Errorf("SchemaFor(%q) = %v, want ErrInvalid", name, err)
		}
		e := newEnv(t)
		if err := outbox.Table(name).Install(t.Context(), e.db.Write()); !errors.Is(err, outbox.ErrInvalid) {
			t.Errorf("Install(%q) = %v, want ErrInvalid", name, err)
		}
		if _, err := outbox.Enqueue(t.Context(), e.db.Write(), msg("x"), outbox.WithTable(name)); !errors.Is(err, outbox.ErrInvalid) {
			t.Errorf("Enqueue(%q) = %v, want ErrInvalid", name, err)
		}
		if _, err := outbox.NewRelay(e.db.Write(), e.pub, outbox.WithRelayTable(name)); !errors.Is(err, outbox.ErrInvalidOption) {
			t.Errorf("NewRelay(%q) = %v, want ErrInvalidOption", name, err)
		}
	}
}

func TestGeneratedIDsArePrefixedAndOrdered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var prev string
	for range 50 {
		id, err := outbox.Enqueue(t.Context(), e.db.Write(), outbox.Message{Subject: "s"})
		if err != nil || !validID(id) || !strings.HasPrefix(id, "evt_") {
			t.Fatalf("Enqueue = %q, %v", id, err)
		}
		if id <= prev {
			t.Fatalf("id %q does not sort after %q", id, prev)
		}
		prev = id
	}
	id, err := outbox.Enqueue(t.Context(), e.db.Write(), outbox.Message{Subject: "s"}, outbox.WithIDFunc(func() string { return "custom-1" }))
	if err != nil || id != "custom-1" {
		t.Fatalf("Enqueue with WithIDFunc = %q, %v", id, err)
	}
}

func TestTimesAreMilliseconds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.enqueue(t, msg("a"))
	var created, next int64
	err := e.db.Read().QueryRowContext(t.Context(), "SELECT created_at, next_attempt_at FROM event_outbox WHERE id = 'a'").Scan(&created, &next)
	if err != nil {
		t.Fatal(err)
	}
	if want := epoch.UnixMilli(); created != want || next != want {
		t.Fatalf("created_at = %d, next_attempt_at = %d, want %d", created, next, want)
	}
	var typ string
	if err := e.db.Read().QueryRowContext(t.Context(), "SELECT typeof(created_at) FROM event_outbox").Scan(&typ); err != nil || typ != "integer" {
		t.Fatalf("typeof = %q, %v", typ, err)
	}
}

func TestPurgeKeepDead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(m outbox.Message) error {
		if m.ID == "dead" {
			return errors.New("nope")
		}
		return nil
	}
	r := e.relay(t, outbox.WithMaxAttempts(1))
	e.enqueue(t, msg("dead"), msg("ok"))
	if _, _, err := r.Once(t.Context()); err != nil { // dead-letters "dead"
		t.Fatal(err)
	}
	if _, _, err := r.Once(t.Context()); err != nil { // publishes "ok"
		t.Fatal(err)
	}
	e.clk.Advance(2 * time.Hour)
	n, err := r.Purge(t.Context(), time.Hour, outbox.KeepDead())
	if err != nil || n != 1 {
		t.Fatalf("Purge(KeepDead) = %d, %v; want only the published row", n, err)
	}
	st, err := r.Status(t.Context())
	if err != nil || st.Dead != 1 || st.Published != 0 {
		t.Fatalf("Status = %+v, %v; the dead row must stay", st, err)
	}
	if n, err := r.Purge(t.Context(), time.Hour); err != nil || n != 1 {
		t.Fatalf("Purge = %d, %v; want the dead row", n, err)
	}
}
