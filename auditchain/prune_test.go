package auditchain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestPrune(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		events      int
		before      time.Duration // offset from epoch
		wantDeleted int64
		wantThrough int64
	}{
		{"nothing old enough", 5, -time.Hour, 0, 0},
		{"first three", 6, 3 * time.Hour, 3, 3},
		{"cutoff in the middle of an hour", 6, 2*time.Hour + time.Minute, 3, 3},
		{"everything keeps the newest", 5, 100 * time.Hour, 4, 4},
		{"single event is kept", 1, 100 * time.Hour, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, _ := fill(t, tt.events)
			n, err := s.Prune(t.Context(), epoch.Add(tt.before))
			if err != nil || n != tt.wantDeleted {
				t.Fatalf("Prune = %d, %v; want %d", n, err, tt.wantDeleted)
			}
			res := verify(t, s)
			wantEvents := int64(tt.events) - tt.wantDeleted
			if tt.wantDeleted > 0 {
				wantEvents++ // the audit.pruned event
			}
			if !res.OK || res.PrunedThrough != tt.wantThrough || res.Events != wantEvents {
				t.Fatalf("Verify = %+v, want pruned through %d and %d events", res, tt.wantThrough, wantEvents)
			}
			// The chain keeps growing after a prune.
			if err := s.Write(t.Context(), event(20)); err != nil {
				t.Fatal(err)
			}
			if res := verify(t, s); !res.OK || res.Events != wantEvents+1 {
				t.Fatalf("Verify after append = %+v", res)
			}
		})
	}
}

func TestPruneRecordsAnEvent(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 4)
	ctx := audit.WithActor(t.Context(), audit.Actor{Kind: audit.KindUser, ID: "admin"})
	if _, err := s.Prune(ctx, epoch.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{Action: auditchain.ActionPruned})
	if err != nil || len(recs) != 1 {
		t.Fatalf("Query = %+v, %v", recs, err)
	}
	e := recs[0].Event
	hash, _ := e.Details["through_hash"].(string)
	if e.Actor.ID != "admin" || e.Target.ID != "2" || e.Details["deleted"] != float64(2) || len(hash) != 64 {
		t.Fatalf("prune event = %+v", e)
	}

	// Without an actor on the context the actor is the system.
	if _, err := s.Prune(t.Context(), epoch.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	recs, err = s.Query(t.Context(), auditchain.Filter{Action: auditchain.ActionPruned, Newest: true, Limit: 1})
	if err != nil || len(recs) != 1 || recs[0].Event.Actor.Kind != audit.KindSystem {
		t.Fatalf("Query = %+v, %v", recs, err)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough != 3 {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestPruneBatches(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	auditchain.SetPruneBatch(s, 4)
	const total = 11 // two full batches and a short one
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		for i := range total {
			e := audit.Event{Action: "bulk.add", Time: epoch.Add(time.Duration(i) * time.Second)}
			if _, err := s.Append(t.Context(), tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Prune(t.Context(), epoch.Add(24*time.Hour))
	// The newest event of the original chain stays, and so do the events
	// Prune appended (one per batch).
	if err != nil || n != total-1 {
		t.Fatalf("Prune = %d, %v; want %d", n, err, total-1)
	}
	res := verify(t, s)
	if !res.OK || res.PrunedThrough != total-1 {
		t.Fatalf("Verify = %+v", res)
	}
	pruned, err := s.Query(t.Context(), auditchain.Filter{Action: auditchain.ActionPruned})
	if err != nil || len(pruned) != 3 {
		t.Fatalf("prune events = %d, %v; want one per batch", len(pruned), err)
	}
}

func TestVerifyDetectsTamperAfterPrune(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate string
		wantAt int64
	}{
		{"edit retained event", "UPDATE auditchain_events SET action = 'x.y' WHERE seq = 5", 5},
		{"delete retained event", "DELETE FROM auditchain_events WHERE seq = 5", 6},
		{"edit anchor hash", "UPDATE auditchain_prune SET through_hash = x'00'", 4},
		{"edit anchor sequence", "UPDATE auditchain_prune SET through_seq = through_seq - 1", 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := fill(t, 8)
			if _, err := s.Prune(t.Context(), epoch.Add(3*time.Hour)); err != nil {
				t.Fatal(err)
			}
			exec(t, db, tt.mutate)
			if res := verify(t, s); res.OK || res.BrokenAt != tt.wantAt {
				t.Fatalf("Verify = %+v, want a break at %d", res, tt.wantAt)
			}
		})
	}
}

func TestAppendAfterEveryEventWasPruned(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 3)
	if _, err := s.Prune(t.Context(), epoch.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Even if an operator emptied the table, the chain continues from the anchor.
	exec(t, db, "DELETE FROM auditchain_events")
	if err := s.Write(t.Context(), event(9)); err != nil {
		t.Fatal(err)
	}
	// The deleted audit.pruned event no longer backs the anchor.
	if res := verify(t, s); res.OK {
		t.Fatalf("Verify = %+v, want a broken anchor", res)
	}
}

func TestVerifyDetectsForgedAnchor(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 8)
	// No Prune ever ran: delete a prefix and forge the anchor for it.
	var hash []byte
	if err := db.Read().QueryRowContext(t.Context(), "SELECT hash FROM auditchain_events WHERE seq = 3").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	exec(t, db, "DELETE FROM auditchain_events WHERE seq <= 3")
	exec(t, db, "INSERT INTO auditchain_prune VALUES (1, 3, ?, 0, 3)", hash)
	res := verify(t, s)
	if res.OK || res.BrokenAt != 3 || res.HeadHash != nil {
		t.Fatalf("Verify = %+v, want a broken anchor at 3", res)
	}
}

func TestPruneOutOfOrderTimesAcrossBatches(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	auditchain.SetPruneBatch(s, 4)
	hours := []int{0, 0, 50, 50, 0, 0, 0, 0, 0, 0, 0, 60}
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		for _, h := range hours {
			e := audit.Event{Action: "bulk.add", Time: epoch.Add(time.Duration(h) * time.Hour)}
			if _, err := s.Append(t.Context(), tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Prune(t.Context(), epoch.Add(10*time.Hour))
	if err != nil || n != 11 {
		t.Fatalf("Prune = %d, %v; want 11", n, err)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough != 11 {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestReservedActionRefused(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	e := event(0)
	e.Action = auditchain.ActionPruned
	write := map[string]func() error{
		"Write": func() error { return s.Write(t.Context(), e) },
		"WriteTx": func() error {
			return db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error { return s.WriteTx(t.Context(), tx, e) })
		},
		"Append": func() error {
			return db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error { _, err := s.Append(t.Context(), tx, e); return err })
		},
	}
	for name, fn := range write {
		if err := fn(); !errors.Is(err, auditchain.ErrReservedAction) {
			t.Errorf("%s error = %v, want ErrReservedAction", name, err)
		}
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("%d events stored, want none", len(recs))
	}
}
