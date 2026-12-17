package auditchain_test

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
)

// seqs returns the sequence numbers of a page.
func seqs(p auditchain.Page) []int64 {
	var out []int64
	for i := range p.Records {
		out = append(out, p.Records[i].Seq)
	}
	return out
}

// listAll pages through everything o selects, returning the sequence numbers.
func listAll(t *testing.T, s *auditchain.Store, o auditchain.ListOptions) (all []int64, pages int) {
	t.Helper()
	for {
		p, err := s.List(t.Context(), o)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		all = append(all, seqs(p)...)
		if p.NextCursor == "" {
			return all, pages
		}
		if pages > 100 {
			t.Fatal("paging does not end")
		}
		o.Cursor = p.NextCursor
	}
}

func TestListPaging(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 7)
	tests := []struct {
		name      string
		o         auditchain.ListOptions
		want      []int64
		wantPages int
	}{
		{"newest first by default", auditchain.ListOptions{Limit: 3}, []int64{7, 6, 5, 4, 3, 2, 1}, 3},
		{"oldest first", auditchain.ListOptions{Limit: 3, Oldest: true}, []int64{1, 2, 3, 4, 5, 6, 7}, 3},
		{"exact multiple has no empty last page", auditchain.ListOptions{Limit: 7}, []int64{7, 6, 5, 4, 3, 2, 1}, 1},
		{"page of one", auditchain.ListOptions{Limit: 1, Oldest: true}, []int64{1, 2, 3, 4, 5, 6, 7}, 7},
		{"default limit", auditchain.ListOptions{}, []int64{7, 6, 5, 4, 3, 2, 1}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, pages := listAll(t, s, tt.o)
			if !slices.Equal(got, tt.want) || pages != tt.wantPages {
				t.Fatalf("seqs = %v in %d pages, want %v in %d", got, pages, tt.want, tt.wantPages)
			}
		})
	}
}

// Events with the same time are ordered by sequence number, and an event
// whose time is earlier than its predecessor's sorts by time.
func TestListOrderIsTimeThenSeq(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for i, off := range []int{2, 1, 1, 3, 1} { // seq 1..5
		e := event(i)
		e.Time = epoch.Add(time.Duration(off) * time.Minute)
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := listAll(t, s, auditchain.ListOptions{Limit: 2})
	if want := []int64{4, 1, 5, 3, 2}; !slices.Equal(got, want) {
		t.Fatalf("newest = %v, want %v", got, want)
	}
	got, _ = listAll(t, s, auditchain.ListOptions{Limit: 2, Oldest: true})
	if want := []int64{2, 3, 5, 1, 4}; !slices.Equal(got, want) {
		t.Fatalf("oldest = %v, want %v", got, want)
	}
}

func TestListFilters(t *testing.T) {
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
		o    auditchain.ListOptions
		want []int64
	}{
		{"all", auditchain.ListOptions{}, []int64{4, 3, 2, 1}},
		{"since is inclusive", auditchain.ListOptions{Since: epoch.Add(2 * time.Hour)}, []int64{4, 3}},
		{"until is exclusive", auditchain.ListOptions{Until: epoch.Add(2 * time.Hour)}, []int64{2, 1}},
		{"time range", auditchain.ListOptions{Since: epoch.Add(time.Hour), Until: epoch.Add(3 * time.Hour)}, []int64{3, 2}},
		{"action", auditchain.ListOptions{Action: "a.one"}, []int64{3, 1}},
		{"outcome", auditchain.ListOptions{Outcome: audit.OutcomeDenied}, []int64{2}},
		{"actor", auditchain.ListOptions{ActorID: "u2"}, []int64{3, 2}},
		{"target kind", auditchain.ListOptions{TargetKind: "k1"}, []int64{2, 1}},
		{"target id", auditchain.ListOptions{TargetID: "x"}, []int64{3, 1}},
		{"combined", auditchain.ListOptions{Action: "a.one", TargetKind: "k2", ActorID: "u2", Oldest: true}, []int64{3}},
		{"no match", auditchain.ListOptions{Action: "nope"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := s.List(t.Context(), tt.o)
			if err != nil {
				t.Fatal(err)
			}
			if got := seqs(p); !slices.Equal(got, tt.want) || p.NextCursor != "" {
				t.Fatalf("seqs = %v cursor %q, want %v and no cursor", got, p.NextCursor, tt.want)
			}
		})
	}
	t.Run("filtered paging", func(t *testing.T) {
		t.Parallel()
		got, pages := listAll(t, s, auditchain.ListOptions{ActorID: "u1", Limit: 1})
		if want := []int64{4, 1}; !slices.Equal(got, want) || pages != 2 {
			t.Fatalf("seqs = %v in %d pages, want %v in 2", got, pages, want)
		}
	})
}

func TestListEmpty(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	p, err := s.List(t.Context(), auditchain.ListOptions{})
	if err != nil || len(p.Records) != 0 || p.NextCursor != "" {
		t.Fatalf("List = %+v, %v; want an empty page", p, err)
	}
}

func TestListLimitClamp(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 5)
	auditchain.SetMaxList(s, 3)
	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{"unset", 0, 3},
		{"negative", -1, 3},
		{"above the cap", 100, 3},
		{"below the cap", 2, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := s.List(t.Context(), auditchain.ListOptions{Limit: tt.limit})
			if err != nil || len(p.Records) != tt.want || p.NextCursor == "" {
				t.Fatalf("List = %d records, cursor %q, %v; want %d and a cursor", len(p.Records), p.NextCursor, err, tt.want)
			}
		})
	}
}

func TestListInvalidCursor(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 3)
	p, err := s.List(t.Context(), auditchain.ListOptions{Limit: 1})
	if err != nil || p.NextCursor == "" {
		t.Fatalf("first page: %+v, %v", p, err)
	}
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	tests := []struct {
		name   string
		cursor string
		oldest bool
	}{
		{"not base64", "!!!", false},
		{"garbage", enc("hello"), false},
		{"unknown version", enc("v9.n.1.1"), false},
		{"bad time", enc("v1.n.x.1"), false},
		{"bad seq", enc("v1.n.1.x"), false},
		{"zero seq", enc("v1.n.1.0"), false},
		{"extra part", enc("v1.n.1.1.1"), false},
		{"other ordering", p.NextCursor, true},
		{"long junk", strings.Repeat("A", 4096), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := s.List(t.Context(), auditchain.ListOptions{Cursor: tt.cursor, Oldest: tt.oldest})
			if !errors.Is(err, auditchain.ErrInvalidCursor) || len(p.Records) != 0 {
				t.Fatalf("List = %+v, %v; want ErrInvalidCursor", p, err)
			}
		})
	}
}

// New events and a prune between pages do not repeat or reorder the pages
// that follow.
func TestListStableWhileChainChanges(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 6)
	p, err := s.List(t.Context(), auditchain.ListOptions{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(t.Context(), event(10)); err != nil { // newer than every event
		t.Fatal(err)
	}
	p2, err := s.List(t.Context(), auditchain.ListOptions{Limit: 2, Cursor: p.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{4, 3}; !slices.Equal(seqs(p), []int64{6, 5}) || !slices.Equal(seqs(p2), want) {
		t.Fatalf("pages = %v, %v", seqs(p), seqs(p2))
	}
}

// An existing database (tables from an earlier run, rows written by another
// Store) lists without a migration, and does not need the time index.
func TestListExistingDatabase(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 4)
	exec(t, db, "DROP INDEX audit_events_at")
	s2, err := auditchain.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := listAll(t, s2, auditchain.ListOptions{Limit: 3})
	if want := []int64{4, 3, 2, 1}; !slices.Equal(got, want) {
		t.Fatalf("seqs = %v, want %v", got, want)
	}
	_ = s
}

func TestListSealedDetails(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 2, auditchain.WithSealer(newKeyring(t)))
	p, err := s.List(t.Context(), auditchain.ListOptions{})
	if err != nil || len(p.Records) != 2 || !p.Records[0].Sealed || p.Records[0].Event.Details["secret"] != "hunter2" {
		t.Fatalf("with key: %+v, %v", p, err)
	}
	keyless, err := auditchain.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	p, err = keyless.List(t.Context(), auditchain.ListOptions{})
	if err != nil || len(p.Records) != 2 || !p.Records[0].Sealed || p.Records[0].Event.Details != nil {
		t.Fatalf("without key: %+v, %v", p, err)
	}
}
