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

// openDB is sqlitetest.Open with its own limit for Install: creating tables
// once is a migration, and on a loaded machine it can pass the default limit of
// the guard. Every other transaction keeps that limit.
func openDB(tb testing.TB, opts ...sqlitetest.Option) *sqlitedb.DB {
	tb.Helper()
	const install = "revisions.install"
	slow := func(i sqlitedb.TxInfo) {
		if i.Name == install && i.Err == nil && i.Held > 2*time.Second {
			tb.Errorf("%s held the write lock for %s", i.Name, i.Held)
		}
	}
	return sqlitetest.Open(tb, append(opts, sqlitetest.Exempt(install), sqlitetest.With(sqlitedb.WithObserver(slow)))...)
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
