package auditchain_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// wantDuplicate fails unless err says that the event's ID is stored.
func wantDuplicate(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, auditchain.ErrDuplicate) || !sqlitedb.IsConstraint(err) {
		t.Fatalf("err = %v, want ErrDuplicate that satisfies IsConstraint", err)
	}
}

// wantReused fails unless err says that another event has the ID.
func wantReused(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, auditchain.ErrIDReused) || errors.Is(err, auditchain.ErrDuplicate) || !sqlitedb.IsConstraint(err) {
		t.Fatalf("err = %v, want ErrIDReused, not ErrDuplicate, that satisfies IsConstraint", err)
	}
}

// wantOtherConstraint fails unless err is a constraint error that says
// nothing about the event with this ID.
func wantOtherConstraint(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, auditchain.ErrDuplicate) || errors.Is(err, auditchain.ErrIDReused) || !sqlitedb.IsConstraint(err) {
		t.Fatalf("err = %v, want a constraint error without ErrDuplicate or ErrIDReused", err)
	}
}

// staleHead reads the chain head as the oldest event, as a writer that lost
// a race does, so that the next sequence number is already taken.
type staleHead struct{ audit.Querier }

func (s staleHead) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.Querier.QueryContext(ctx, strings.Replace(query, "ORDER BY seq DESC", "ORDER BY seq ASC", 1), args...)
}

// failingLookup cannot look an event up by its ID.
type failingLookup struct{ audit.Querier }

func (f failingLookup) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "WHERE id = ?") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	return f.Querier.QueryRowContext(ctx, query, args...)
}

func TestDuplicateID(t *testing.T) {
	t.Parallel()
	inTx := func(t *testing.T, db *sqlitedb.DB, fn func(tx *sqlitedb.Tx) error) error {
		t.Helper()
		return db.Tx(t.Context(), "test", fn)
	}
	tests := []struct {
		name  string
		write func(t *testing.T, s *auditchain.Store, db *sqlitedb.DB, e audit.Event) error
	}{
		{"Append", func(t *testing.T, s *auditchain.Store, db *sqlitedb.DB, e audit.Event) error {
			t.Helper()
			return inTx(t, db, func(tx *sqlitedb.Tx) error {
				_, err := s.Append(t.Context(), tx, e)
				return err
			})
		}},
		{"Write", func(t *testing.T, s *auditchain.Store, _ *sqlitedb.DB, e audit.Event) error {
			t.Helper()
			return s.Write(t.Context(), e)
		}},
		{"WriteTx", func(t *testing.T, s *auditchain.Store, db *sqlitedb.DB, e audit.Event) error {
			t.Helper()
			return inTx(t, db, func(tx *sqlitedb.Tx) error { return s.WriteTx(t.Context(), tx, e) })
		}},
		{"Recorder.Record", func(t *testing.T, s *auditchain.Store, _ *sqlitedb.DB, e audit.Event) error {
			t.Helper()
			return audit.New(s).Record(t.Context(), e)
		}},
		{"Recorder.RecordTx", func(t *testing.T, s *auditchain.Store, db *sqlitedb.DB, e audit.Event) error {
			t.Helper()
			return inTx(t, db, func(tx *sqlitedb.Tx) error { return audit.New(s).RecordTx(t.Context(), tx, e) })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t)
			if err := tt.write(t, s, db, event(0)); err != nil {
				t.Fatal(err)
			}
			wantDuplicate(t, tt.write(t, s, db, event(0)))
			other := event(1)
			other.ID = event(0).ID
			wantReused(t, tt.write(t, s, db, other))
			if res := verify(t, s); !res.OK || res.Events != 1 {
				t.Fatalf("Verify = %+v", res)
			}
		})
	}
}

func TestDuplicateKeepsTransactionUsable(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	exec(t, db, "CREATE TABLE change (n INTEGER) STRICT")
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO change VALUES (1)"); err != nil {
			return err
		}
		if _, err := s.Append(t.Context(), tx, event(0)); err != nil {
			return err
		}
		// The first copy is not committed yet.
		_, err := s.Append(t.Context(), tx, event(0))
		wantDuplicate(t, err)
		seq, err := s.Append(t.Context(), tx, event(1))
		if seq != 2 {
			t.Errorf("seq = %d, want 2", seq)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var changes int
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM change").Scan(&changes); err != nil || changes != 1 {
		t.Fatalf("changes = %d, %v; want 1", changes, err)
	}
	if res := verify(t, s); !res.OK || res.Events != 2 {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestDuplicateSequenceNumber(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 2)
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		_, err := s.Append(t.Context(), staleHead{tx}, event(2))
		wantOtherConstraint(t, err)
		// With the ID stored too, the event is a duplicate.
		_, err = s.Append(t.Context(), staleHead{tx}, event(0))
		wantDuplicate(t, err)
		_, err = s.Append(t.Context(), tx, event(2))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := verify(t, s); !res.OK || res.Events != 3 {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestOtherConstraintIsNotDuplicate(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	exec(t, db, "CREATE TRIGGER refuse BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'no'); END")
	wantOtherConstraint(t, s.Write(t.Context(), event(0)))
}

func TestDuplicateLookupFails(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 1)
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		return s.WriteTx(t.Context(), failingLookup{tx}, event(0))
	})
	wantOtherConstraint(t, err)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the lookup's error too", err)
	}
}

func TestPrunedIDIsAcceptedAgain(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 2)
	if n, err := s.Prune(t.Context(), epoch.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want 1", n, err)
	}
	// Nothing of the pruned event is left to compare with: another event
	// under its ID is accepted, and the same event then differs from that one.
	other := event(1)
	other.ID = event(0).ID
	if err := s.Write(t.Context(), other); err != nil {
		t.Fatalf("Write of a pruned ID: %v", err)
	}
	wantReused(t, s.Write(t.Context(), event(0)))
}

func FuzzDuplicateID(f *testing.F) {
	for _, id := range []string{"evt_1", " ", "a'b", "a%_", "a\x00b", "\xff", strings.Repeat("x", 4096)} {
		f.Add(id)
	}
	f.Fuzz(func(t *testing.T, id string) {
		if id == "" {
			t.Skip("an empty ID is replaced by a new one")
		}
		s, _ := newStore(t)
		e := event(0)
		e.ID = id
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		wantDuplicate(t, s.Write(t.Context(), e))
		e.Reason = "other"
		wantReused(t, s.Write(t.Context(), e))
		e.ID = id + "x"
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatalf("another ID: %v", err)
		}
	})
}

func BenchmarkWriteDuplicate(b *testing.B) {
	db := sqlitetest.Open(b)
	s, err := auditchain.New(b.Context(), db)
	if err != nil {
		b.Fatal(err)
	}
	e := audit.Event{ID: "evt_1", Action: "a.b"}
	if err := s.Write(b.Context(), e); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if err := s.Write(b.Context(), e); !errors.Is(err, auditchain.ErrDuplicate) {
			b.Fatal(err)
		}
	}
}
