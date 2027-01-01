package revisions_test

import (
	"context"
	"errors"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

var epoch = time.Date(2026, 3, 4, 5, 6, 7, 8_000_000, time.UTC)

var errBad = errors.New("bad document")

func accept(context.Context, string, []byte) error { return nil }

func reject(context.Context, string, []byte) error { return errBad }

func newStore(tb testing.TB, opts ...sqlitetest.Option) (*revisions.Store, *sqlitedb.DB) {
	tb.Helper()
	db := openDB(tb, opts...)
	if err := revisions.Install(tb.Context(), db); err != nil {
		tb.Fatal(err)
	}
	s, err := revisions.New(db, revisions.WithClock(func() time.Time { return epoch }))
	if err != nil {
		tb.Fatal(err)
	}
	return s, db
}

// openDB is sqlitetest.Open without its guard on how long a write transaction
// may take. The guard goes by the wall clock, which a loaded machine with the
// race detector passes at times, and no test here is about speed. An option of
// the caller can still set it.
func openDB(tb testing.TB, opts ...sqlitetest.Option) *sqlitedb.DB {
	tb.Helper()
	return sqlitetest.Open(tb, append([]sqlitetest.Option{sqlitetest.TxMax(0)}, opts...)...)
}

// add appends content as the next revision of name.
func add(tb testing.TB, s *revisions.Store, name, content string) revisions.Revision {
	tb.Helper()
	latest, err := s.Latest(tb.Context(), name)
	if err != nil {
		tb.Fatal(err)
	}
	r, err := s.Append(tb.Context(), revisions.Draft{Name: name, Content: []byte(content)}, latest)
	if err != nil {
		tb.Fatal(err)
	}
	return r
}

func activate(tb testing.TB, s *revisions.Store, name string, number, expect int64) revisions.Head {
	tb.Helper()
	h, err := s.Activate(tb.Context(), revisions.Activation{Name: name, Number: number, ExpectActive: expect}, accept)
	if err != nil {
		tb.Fatal(err)
	}
	return h
}

// wantActive checks the active number and sequence of name; number 0 means
// that nothing is active.
func wantActive(tb testing.TB, s *revisions.Store, name string, number int64, sequence uint64) {
	tb.Helper()
	r, h, err := s.Active(tb.Context(), name)
	if number == 0 {
		if !errors.Is(err, revisions.ErrNotActive) {
			tb.Fatalf("Active = %d, %v; want ErrNotActive", h.Number, err)
		}
		return
	}
	if err != nil {
		tb.Fatal(err)
	}
	if r.Number != number || h.Number != number || h.Sequence != sequence {
		tb.Fatalf("active = revision %d, head %d, sequence %d; want %d, sequence %d", r.Number, h.Number, h.Sequence, number, sequence)
	}
}

func exec(tb testing.TB, db *sqlitedb.DB, query string, args ...any) {
	tb.Helper()
	if _, err := db.Write().ExecContext(tb.Context(), query, args...); err != nil {
		tb.Fatal(err)
	}
}
