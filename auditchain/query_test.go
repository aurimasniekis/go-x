package auditchain_test

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestQueryFilters(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	events := []audit.Event{
		{Action: "a.one", Outcome: audit.OutcomeSuccess, Actor: audit.Actor{ID: "u1"}, Target: audit.Target{Kind: "k1", ID: "x"}},
		{Action: "a.two", Outcome: audit.OutcomeDenied, Actor: audit.Actor{ID: "u2"}, Target: audit.Target{Kind: "k1", ID: "y"}},
		{Action: "a.one", Outcome: audit.OutcomeFailure, Actor: audit.Actor{ID: "u2"}, Target: audit.Target{Kind: "k2", ID: "x"}},
		{Action: "a.three", Outcome: audit.OutcomeSuccess, Actor: audit.Actor{ID: "u1"}},
	}
	for i, e := range events {
		e.Time = epoch.Add(time.Duration(i) * time.Hour)
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		f    auditchain.Filter
		want []int64
	}{
		{"all", auditchain.Filter{}, []int64{1, 2, 3, 4}},
		{"newest first", auditchain.Filter{Newest: true}, []int64{4, 3, 2, 1}},
		{"limit", auditchain.Filter{Limit: 2}, []int64{1, 2}},
		{"after seq", auditchain.Filter{AfterSeq: 2}, []int64{3, 4}},
		{"since", auditchain.Filter{Since: epoch.Add(2 * time.Hour)}, []int64{3, 4}},
		{"until is exclusive", auditchain.Filter{Until: epoch.Add(2 * time.Hour)}, []int64{1, 2}},
		{"action", auditchain.Filter{Action: "a.one"}, []int64{1, 3}},
		{"outcome", auditchain.Filter{Outcome: audit.OutcomeDenied}, []int64{2}},
		{"actor", auditchain.Filter{ActorID: "u2"}, []int64{2, 3}},
		{"target kind", auditchain.Filter{TargetKind: "k1"}, []int64{1, 2}},
		{"target id", auditchain.Filter{TargetID: "x"}, []int64{1, 3}},
		{"combined", auditchain.Filter{Action: "a.one", TargetKind: "k2", ActorID: "u2"}, []int64{3}},
		{"no match", auditchain.Filter{Action: "nope"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recs, err := s.Query(t.Context(), tt.f)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, r := range recs {
				got = append(got, r.Seq)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("seqs = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQueryIsBounded(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	n := auditchain.DefaultQueryLimit + 5 // stored: 1200, a few more than the default
	for range n/200 + 1 {                 // short transactions: the test database limits how long the writer is held
		err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
			for range 200 {
				if _, err := s.Append(t.Context(), tx, audit.Event{Action: "bulk.add"}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{"default", 0, auditchain.DefaultQueryLimit},
		{"explicit", 7, 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recs, err := s.Query(t.Context(), auditchain.Filter{Limit: tt.limit})
			if err != nil || len(recs) != tt.want {
				t.Fatalf("Query = %d records, %v; want %d", len(recs), err, tt.want)
			}
		})
	}
}

func TestQueryLimitClamp(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for i := range 5 {
		if err := s.Write(t.Context(), event(i)); err != nil {
			t.Fatal(err)
		}
	}
	auditchain.SetMaxQuery(s, 3)
	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{"unset uses the default, then the cap", 0, 3},
		{"above the cap is lowered", 100, 3},
		{"below the cap is kept", 2, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recs, err := s.Query(t.Context(), auditchain.Filter{Limit: tt.limit})
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != tt.want {
				t.Fatalf("got %d records, want %d", len(recs), tt.want)
			}
		})
	}
}
