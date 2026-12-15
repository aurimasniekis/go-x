package changefeed_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestRecordValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		c       changefeed.Change
		invalid bool
	}{
		{"valid", changefeed.Change{Type: "t", ID: "1", Action: "a"}, false},
		{"full", changefeed.Change{Scope: "s", Type: "t", ID: "1", Action: "a", Version: 3}, false},
		{"no type", changefeed.Change{ID: "1", Action: "a"}, true},
		{"no id", changefeed.Change{Type: "t", Action: "a"}, true},
		{"no action", changefeed.Change{Type: "t", ID: "1"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			err := e.db.Tx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
				_, err := e.rec.Record(t.Context(), tx, tt.c)
				return err
			})
			if got := errors.Is(err, changefeed.ErrInvalid); got != tt.invalid {
				t.Fatalf("ErrInvalid = %v, err = %v", got, err)
			}
			if !tt.invalid && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecordAssignsSeqAndTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	e := newEnv(t, changefeed.WithClock(func() time.Time { return at }), changefeed.WithClock(nil), nil)
	e.record(t, ch("a"), changefeed.Change{Seq: 99, At: 1, Scope: "s", Type: "doc", ID: "b", Action: changefeed.Updated, Version: 2})
	got, err := changefeed.Since(t.Context(), e.db.Read(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []changefeed.Change{
		{Seq: 1, At: at.UnixMilli(), Type: "doc", ID: "a", Action: "created"},
		{Seq: 2, At: at.UnixMilli(), Scope: "s", Type: "doc", ID: "b", Action: "updated", Version: 2},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestReadAndPrune(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := newEnv(t)
	r := e.db.Read()
	if o, _ := changefeed.Oldest(ctx, r); o != 0 {
		t.Fatalf("empty oldest = %d", o)
	}
	if l, _ := changefeed.Latest(ctx, r); l != 0 {
		t.Fatalf("empty latest = %d", l)
	}
	e.record(t, ch("1"), ch("2"), ch("3"), ch("4"))

	tests := []struct {
		name        string
		after       int64
		limit       int
		wantSeqs    []int64
		wantInvalid bool
	}{
		{"all", 0, 10, []int64{1, 2, 3, 4}, false},
		{"limited", 0, 2, []int64{1, 2}, false},
		{"after", 2, 10, []int64{3, 4}, false},
		{"after newest", 4, 10, nil, false},
		{"zero limit", 0, 0, nil, true},
	}
	for _, tt := range tests {
		got, err := changefeed.Since(ctx, r, tt.after, tt.limit)
		if errors.Is(err, changefeed.ErrInvalid) != tt.wantInvalid {
			t.Fatalf("%s: err = %v", tt.name, err)
		}
		var seqs []int64
		for _, c := range got {
			seqs = append(seqs, c.Seq)
		}
		if len(seqs) != len(tt.wantSeqs) {
			t.Fatalf("%s: got %v, want %v", tt.name, seqs, tt.wantSeqs)
		}
	}

	n, err := changefeed.Prune(ctx, e.db.Write(), 3)
	if err != nil || n != 2 {
		t.Fatalf("Prune = %d, %v", n, err)
	}
	if o, _ := changefeed.Oldest(ctx, r); o != 3 {
		t.Fatalf("oldest = %d", o)
	}
	// Sequence numbers are never reused after pruning everything.
	if _, err := changefeed.Prune(ctx, e.db.Write(), 100); err != nil {
		t.Fatal(err)
	}
	e.record(t, ch("5"))
	if o, _ := changefeed.Oldest(ctx, r); o != 5 {
		t.Fatalf("seq reused: oldest = %d", o)
	}
}

func TestPublishOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sub := e.bus.Subscribe(8, changefeed.Topic)
	defer sub.Close()
	boom := errors.New("boom")

	err := e.db.Tx(t.Context(), "rollback", func(tx *sqlitedb.Tx) error {
		if _, err := e.rec.Record(t.Context(), tx, ch("lost")); err != nil {
			return err
		}
		select {
		case c := <-sub.C():
			t.Errorf("published before commit: %+v", c)
		default:
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	select {
	case c := <-sub.C():
		t.Fatalf("published after rollback: %+v", c)
	default:
	}
	if n, _ := changefeed.Latest(t.Context(), e.db.Read()); n != 0 {
		t.Fatalf("rolled back row visible: latest = %d", n)
	}

	e.record(t, ch("kept"))
	select {
	case c := <-sub.C():
		if c.ID != "kept" || c.Seq != 1 || c.At == 0 {
			t.Fatalf("published %+v", c)
		}
	default:
		t.Fatal("nothing published after commit")
	}
}

func TestNilBusRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := changefeed.NewRecorder(nil)
	err := e.db.Tx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
		_, err := rec.Record(t.Context(), tx, ch("x"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// No table: every operation fails with a wrapped database error.
	db := openBare(t)
	r := db.Read()
	if _, err := changefeed.Since(ctx, r, 0, 1); err == nil {
		t.Error("Since: nil error")
	}
	if _, err := changefeed.Oldest(ctx, r); err == nil {
		t.Error("Oldest: nil error")
	}
	if _, err := changefeed.Latest(ctx, r); err == nil {
		t.Error("Latest: nil error")
	}
	if _, err := changefeed.Prune(ctx, db.Write(), 1); err == nil {
		t.Error("Prune: nil error")
	}
	err := db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
		_, err := changefeed.NewRecorder(pubsub.New[changefeed.Change]()).Record(ctx, tx, ch("x"))
		return err
	})
	if err == nil {
		t.Error("Record: nil error")
	}
}

func BenchmarkRecord(b *testing.B) {
	db := openBare(b)
	ctx := b.Context()
	if err := changefeed.Install(ctx, db.Write()); err != nil {
		b.Fatal(err)
	}
	rec := changefeed.NewRecorder(nil)
	for b.Loop() {
		err := db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
			_, err := rec.Record(ctx, tx, ch("x"))
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestSchemaIsStrictAndMillis(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if err := changefeed.Verify(t.Context(), e.db.Read()); err != nil {
		t.Fatal(err)
	}
	// STRICT rejects text in an INTEGER column.
	_, err := e.db.Write().ExecContext(t.Context(),
		"INSERT INTO changes (at, type, id, action) VALUES ('yesterday', 't', '1', 'a')")
	if err == nil {
		t.Fatal("STRICT table accepted text in at")
	}
	at := time.UnixMilli(1_700_000_000_123)
	rec := changefeed.NewRecorder(nil, changefeed.WithClock(func() time.Time { return at }))
	err = e.db.Tx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
		_, err := rec.Record(t.Context(), tx, ch("a"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var raw int64
	if err := e.db.Read().QueryRowContext(t.Context(), "SELECT at FROM changes").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != 1_700_000_000_123 {
		t.Fatalf("stored at = %d, want milliseconds", raw)
	}
}

func TestInstallIdempotentAndVerifyMissing(t *testing.T) {
	t.Parallel()
	db := openBare(t)
	ctx := t.Context()
	if err := changefeed.Verify(ctx, db.Read()); !errors.Is(err, changefeed.ErrTableMissing) {
		t.Fatalf("Verify on empty db = %v", err)
	}
	for range 2 {
		if err := changefeed.Install(ctx, db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	if err := changefeed.Verify(ctx, db.Read()); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRefusesOtherColumns(t *testing.T) {
	t.Parallel()
	db := openBare(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE changes (seq INTEGER PRIMARY KEY, note TEXT)"); err != nil {
		t.Fatal(err)
	}
	err := changefeed.Install(ctx, db.Write())
	if !errors.Is(err, changefeed.ErrSchemaMismatch) {
		t.Fatalf("Install = %v, want ErrSchemaMismatch", err)
	}
}

// legacySchema is the table of the previous version: same columns, not STRICT,
// microseconds.
const legacySchema = `CREATE TABLE changes (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
)`

// migrationSQL is the migration documented in the README.
const migrationSQL = `CREATE TABLE changes_new (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
) STRICT;
INSERT INTO changes_new (seq, at, scope, type, id, action, version)
    SELECT seq, at / 1000, scope, type, id, action, version FROM changes;
UPDATE sqlite_sequence SET seq = (SELECT seq FROM sqlite_sequence WHERE name = 'changes')
    WHERE name = 'changes_new';
DROP TABLE changes;
ALTER TABLE changes_new RENAME TO changes;`

func TestLegacyTableRefusedThenMigrated(t *testing.T) {
	t.Parallel()
	db := openBare(t)
	ctx := t.Context()
	w := db.Write()
	if _, err := w.ExecContext(ctx, legacySchema); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(ctx,
		"INSERT INTO changes (at, type, id, action) VALUES (1700000000123456, 't', '1', 'a'), (1700000000123999, 't', '2', 'a')"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(ctx, "DELETE FROM changes WHERE seq = 2"); err != nil {
		t.Fatal(err)
	}
	err := changefeed.Install(ctx, w)
	if !errors.Is(err, changefeed.ErrSchemaMismatch) || !strings.Contains(err.Error(), "STRICT") {
		t.Fatalf("Install on legacy table = %v", err)
	}
	if _, err := w.ExecContext(ctx, migrationSQL); err != nil {
		t.Fatal(err)
	}
	if err := changefeed.Install(ctx, w); err != nil {
		t.Fatal(err)
	}
	got, err := changefeed.Since(ctx, w, 0, 10)
	if err != nil || len(got) != 1 || got[0].At != 1700000000123 {
		t.Fatalf("migrated rows = %+v, %v", got, err)
	}
	// The sequence counter survives: seq 2 is not reused.
	rec := changefeed.NewRecorder(nil)
	err = db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
		seq, err := rec.Record(ctx, tx, ch("x"))
		if seq != 3 {
			t.Errorf("seq = %d, want 3", seq)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCustomTable(t *testing.T) {
	t.Parallel()
	db := openBare(t)
	ctx := t.Context()
	tbl := changefeed.Table("app_changes")
	if err := tbl.Install(ctx, db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := tbl.Verify(ctx, db.Read()); err != nil {
		t.Fatal(err)
	}
	// The default table was not created.
	if err := changefeed.Verify(ctx, db.Read()); !errors.Is(err, changefeed.ErrTableMissing) {
		t.Fatalf("default table: %v", err)
	}
	ddl, err := changefeed.SchemaFor("app_changes")
	if err != nil || !strings.HasPrefix(ddl, "CREATE TABLE IF NOT EXISTS app_changes (") || !strings.HasSuffix(ddl, "STRICT") {
		t.Fatalf("SchemaFor = %q, %v", ddl, err)
	}
	rec := changefeed.NewRecorder(nil, changefeed.WithTable("app_changes"))
	err = db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
		_, err := rec.Record(ctx, tx, ch("a"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := tbl.Since(ctx, db.Read(), 0, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("Since = %+v, %v", got, err)
	}
	if l, _ := tbl.Latest(ctx, db.Read()); l != 1 {
		t.Fatalf("Latest = %d", l)
	}
	if o, _ := tbl.Oldest(ctx, db.Read()); o != 1 {
		t.Fatalf("Oldest = %d", o)
	}
	if n, err := tbl.Prune(ctx, db.Write(), 5); err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v", n, err)
	}
}

func TestInvalidTableName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openBare(t)
	for _, name := range []string{"", "a b", "x; DROP TABLE y", "1abc", "a-b"} {
		if _, err := changefeed.SchemaFor(name); !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("SchemaFor(%q) = %v", name, err)
		}
		tbl := changefeed.Table(name)
		if err := tbl.Install(ctx, db.Write()); !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("Install(%q) = %v", name, err)
		}
		if err := tbl.Verify(ctx, db.Read()); !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("Verify(%q) = %v", name, err)
		}
		if _, err := tbl.Since(ctx, db.Read(), 0, 1); !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("Since(%q) = %v", name, err)
		}
		if _, err := tbl.Latest(ctx, db.Read()); !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("Latest(%q) = %v", name, err)
		}
		if _, err := tbl.Prune(ctx, db.Write(), 1); !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("Prune(%q) = %v", name, err)
		}
		rec := changefeed.NewRecorder(nil, changefeed.WithTable(name))
		err := db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
			_, err := rec.Record(ctx, tx, ch("a"))
			return err
		})
		if !errors.Is(err, changefeed.ErrInvalid) {
			t.Errorf("Record(%q) = %v", name, err)
		}
	}
}
