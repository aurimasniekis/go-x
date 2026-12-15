package auditchain_test

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

var errRollback = errors.New("test: roll back")

func TestAppendInTransaction(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	// Commit: sequence numbers count up across transactions.
	for want := int64(1); want <= 2; want++ {
		var seq int64
		err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
			var err error
			seq, err = s.Append(t.Context(), tx, event(int(want)))
			return err
		})
		if err != nil || seq != want {
			t.Fatalf("Append = %d, %v; want %d", seq, err, want)
		}
	}
	// Rollback: the event vanishes and the next one reuses the number.
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		if seq, err := s.Append(t.Context(), tx, event(7)); err != nil || seq != 3 {
			t.Fatalf("Append = %d, %v; want 3", seq, err)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("Tx = %v", err)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) != 2 {
		t.Fatalf("Query = %d records, %v; want 2", len(recs), err)
	}
	if err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		seq, err := s.Append(t.Context(), tx, event(8))
		if seq != 3 {
			t.Errorf("seq after rollback = %d, want 3", seq)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res := verify(t, s); !res.OK || res.Events != 3 {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestAppendDefaultsAndErrors(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		_, err := s.Append(t.Context(), tx, audit.Event{})
		return err
	})
	if !errors.Is(err, audit.ErrInvalidEvent) {
		t.Fatalf("empty event: %v, want ErrInvalidEvent", err)
	}
	err = db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		e := audit.Event{Action: "a.b", Details: map[string]any{"bad": make(chan int)}}
		_, err := s.Append(t.Context(), tx, e)
		return err
	})
	if err == nil {
		t.Fatal("unencodable details: want an error")
	}
	if err := s.Write(t.Context(), audit.Event{Action: "a.b", Meta: audit.Meta{IP: netip.MustParseAddr("192.0.2.1")}}); err != nil {
		t.Fatal(err)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) != 1 {
		t.Fatalf("Query = %v, %v", recs, err)
	}
	e := recs[0].Event
	if len(e.ID) != 30 || !strings.HasPrefix(e.ID, "evt_") || e.ID != strings.ToLower(e.ID) || !e.Time.Equal(epoch) || e.Meta.IP.String() != "192.0.2.1" {
		t.Fatalf("defaults not applied: %+v", e)
	}
	if res := verify(t, s); !res.OK {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestRecorderRecordTx(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	rec := audit.New(s, audit.WithNow(func() time.Time { return epoch }))
	ctx := audit.WithActor(t.Context(), audit.Actor{Kind: audit.KindUser, ID: "u9"})
	err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		return rec.RecordTx(ctx, tx, audit.Event{Action: "user.login"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Record(ctx, audit.Event{Action: "user.logout"}); err != nil {
		t.Fatal(err)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{ActorID: "u9"})
	if err != nil || len(recs) != 2 || recs[1].Event.Action != "user.logout" {
		t.Fatalf("Query = %+v, %v", recs, err)
	}
}

func TestConcurrentWrites(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	const n = 16
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			e := event(i)
			e.ID = ""
			if err := s.Write(t.Context(), e); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if res := verify(t, s); !res.OK || res.Events != n || res.HeadSeq != n {
		t.Fatalf("Verify = %+v", res)
	}
}

// failingQuerier fails every call.
type failingQuerier struct{ err error }

func (f failingQuerier) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, f.err
}

func (f failingQuerier) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, f.err
}

func (f failingQuerier) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

func TestQuerierError(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if err := s.WriteTx(t.Context(), failingQuerier{errRollback}, event(0)); !errors.Is(err, errRollback) {
		t.Fatalf("WriteTx = %v, want the querier's error", err)
	}
}

func TestNew(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	tests := []struct {
		name string
		db   *sqlitedb.DB
		opts []auditchain.Option
	}{
		{"nil database", nil, nil},
		{"nil sealer", db, []auditchain.Option{auditchain.WithSealer(nil)}},
		{"nil clock", db, []auditchain.Option{auditchain.WithClock(nil)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auditchain.New(t.Context(), tt.db, tt.opts...); !errors.Is(err, auditchain.ErrInvalidOption) {
				t.Fatalf("New = %v, want ErrInvalidOption", err)
			}
		})
	}
	if _, err := auditchain.New(t.Context(), db, nil); err != nil {
		t.Fatalf("nil option: %v", err)
	}
	// New twice over the same database keeps the chain.
	if _, err := auditchain.New(t.Context(), db); err != nil {
		t.Fatalf("second New: %v", err)
	}
}
