package auditchain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
)

func TestInstallVerify(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	ctx := t.Context()
	if err := auditchain.Verify(ctx, db.Read()); !errors.Is(err, auditchain.ErrTableMissing) {
		t.Fatalf("Verify on empty database = %v, want ErrTableMissing", err)
	}
	// The exported Schema, applied by hand as an app's migration would.
	if _, err := db.Write().ExecContext(ctx, auditchain.Schema); err != nil {
		t.Fatal(err)
	}
	if err := auditchain.Verify(ctx, db.Read()); err != nil {
		t.Fatalf("Verify after Schema: %v", err)
	}
	for range 2 {
		if err := auditchain.Install(ctx, db.Write()); err != nil {
			t.Fatalf("Install: %v", err)
		}
	}
	got, err := auditchain.SchemaFor(auditchain.DefaultTables())
	if err != nil || got != auditchain.Schema {
		t.Fatalf("SchemaFor(default) differs from Schema: %v", err)
	}
}

func TestInstallRefusesOldTables(t *testing.T) {
	t.Parallel()
	for name, ddl := range map[string]string{
		"other columns": "CREATE TABLE audit_events (seq INTEGER PRIMARY KEY, at INTEGER NOT NULL)",
		"not strict": strings.Replace(strings.Replace(auditchain.Schema, ") STRICT;", ");", 1), ") STRICT;", ");", 1) +
			"",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := newDB(t)
			exec(t, db, ddl)
			if err := auditchain.Install(t.Context(), db.Write()); !errors.Is(err, auditchain.ErrSchemaMismatch) {
				t.Fatalf("Install = %v, want ErrSchemaMismatch", err)
			}
			if _, err := auditchain.New(t.Context(), db); !errors.Is(err, auditchain.ErrSchemaMismatch) {
				t.Fatalf("New = %v, want ErrSchemaMismatch", err)
			}
			if err := auditchain.Verify(t.Context(), db.Read()); err == nil {
				t.Fatal("Verify = nil, want an error")
			}
		})
	}
}

func TestCustomTables(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s, err := auditchain.New(t.Context(), db,
		auditchain.WithEventsTable("app_audit"), auditchain.WithPruneTable("app_audit_prune"),
		auditchain.WithClock(func() time.Time { return epoch }))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := s.Write(t.Context(), event(i)); err != nil {
			t.Fatal(err)
		}
	}
	if res := verify(t, s); !res.OK || res.Events != 3 {
		t.Fatalf("Verify = %+v", res)
	}
	if n, err := s.Prune(t.Context(), epoch.Add(90*time.Minute)); err != nil || n != 2 {
		t.Fatalf("Prune = %d, %v", n, err)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough == 0 {
		t.Fatalf("Verify after prune = %+v", res)
	}
	tables := auditchain.Tables{Events: "app_audit", Prune: "app_audit_prune"}
	if err := tables.Verify(t.Context(), db.Read()); err != nil {
		t.Fatal(err)
	}
	if err := auditchain.Verify(t.Context(), db.Read()); !errors.Is(err, auditchain.ErrTableMissing) {
		t.Fatalf("default tables should not exist: %v", err)
	}
	for _, bad := range []auditchain.Tables{{"a b", "p"}, {"e", ""}, {"same", "SAME"}, {"x;drop", "y"}} {
		if _, err := auditchain.SchemaFor(bad); !errors.Is(err, auditchain.ErrInvalidOption) {
			t.Errorf("SchemaFor(%+v) = %v, want ErrInvalidOption", bad, err)
		}
	}
	if _, err := auditchain.New(t.Context(), newDB(t), auditchain.WithEventsTable("1bad")); !errors.Is(err, auditchain.ErrInvalidOption) {
		t.Fatalf("New with bad name = %v", err)
	}
}

func TestMillisecondTimes(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	at := epoch.Add(1234567 * time.Microsecond) // sub-millisecond part is dropped
	if err := s.Write(t.Context(), audit.Event{Action: "a.b", Time: at}); err != nil {
		t.Fatal(err)
	}
	var stored int64
	if err := db.Read().QueryRowContext(t.Context(), "SELECT at FROM audit_events").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if want := at.UnixMilli(); stored != want {
		t.Fatalf("stored at = %d, want %d", stored, want)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{Since: at.Truncate(time.Millisecond)})
	if err != nil || len(recs) != 1 || !recs[0].Event.Time.Equal(at.Truncate(time.Millisecond)) {
		t.Fatalf("Query = %+v, %v", recs, err)
	}
}

func TestIDs(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for range 3 {
		if err := s.Write(t.Context(), audit.Event{Action: "a.b"}); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) != 3 {
		t.Fatalf("Query = %v, %v", recs, err)
	}
	for i, r := range recs {
		if !strings.HasPrefix(r.Event.ID, "evt_") || len(r.Event.ID) != 30 {
			t.Fatalf("id %q is not evt_ + ULID", r.Event.ID)
		}
		if i > 0 && r.Event.ID <= recs[i-1].Event.ID {
			t.Fatalf("ids not increasing: %q after %q", r.Event.ID, recs[i-1].Event.ID)
		}
	}
	n := 0
	s2, _ := newStore(t, auditchain.WithIDFunc(func() string { n++; return "custom-" + string(rune('0'+n)) }))
	if err := s2.Write(t.Context(), audit.Event{Action: "a.b"}); err != nil {
		t.Fatal(err)
	}
	if recs, _ := s2.Query(t.Context(), auditchain.Filter{}); len(recs) != 1 || recs[0].Event.ID != "custom-1" {
		t.Fatalf("custom id: %+v", recs)
	}
	if _, err := auditchain.New(t.Context(), newDB(t), auditchain.WithIDFunc(nil)); !errors.Is(err, auditchain.ErrInvalidOption) {
		t.Fatalf("nil IDFunc = %v", err)
	}
}
