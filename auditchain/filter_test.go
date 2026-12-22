package auditchain_test

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
)

// fillChannels writes events with seq 1.. for the actions and channels below,
// one hour apart.
func fillChannels(t *testing.T) *auditchain.Store {
	t.Helper()
	s, _ := newStore(t)
	for i, e := range []struct{ action, via string }{
		{"user.login", "http"},     // 1
		{"user.logout", "cli"},     // 2
		{"user_x.login", "http"},   // 3
		{"userAx.login", "http"},   // 4
		{"job%.run", "cli"},        // 5
		{"jobs.run", "cli"},        // 6
		{`back\slash`, "http"},     // 7
		{"User.login", "HTTP"},     // 8
		{"user.delete", "http"},    // 9
		{"user", ""},               // 10
		{"user.rename", "http"},    // 11
		{"\xff\xff.odd", "http-2"}, // 12
	} {
		ev := event(i)
		ev.Action, ev.Meta.Via = e.action, e.via
		ev.Actor.Via = "api_key" // must not be what Via selects
		ev.Time = epoch.Add(time.Duration(i) * time.Hour)
		if err := s.Write(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestActionPrefixAndViaFilters(t *testing.T) {
	t.Parallel()
	s := fillChannels(t)
	tests := []struct {
		name        string
		action      string
		prefix, via string
		want        []int64 // oldest first
	}{
		{name: "prefix", prefix: "user.", want: []int64{1, 2, 9, 11}},
		{name: "prefix includes the exact action", prefix: "user", want: []int64{1, 2, 3, 4, 9, 10, 11}},
		{name: "underscore is literal", prefix: "user_", want: []int64{3}},
		{name: "percent is literal", prefix: "job%", want: []int64{5}},
		{name: "lone percent", prefix: "%"},
		{name: "lone underscore", prefix: "_"},
		{name: "backslash is literal", prefix: `back\`, want: []int64{7}},
		{name: "case matters", prefix: "User", want: []int64{8}},
		{name: "bytes with no upper bound", prefix: "\xff", want: []int64{12}},
		{name: "via", via: "http", want: []int64{1, 3, 4, 7, 9, 11}},
		{name: "via is exact", via: "htt"},
		{name: "via is not the actor's", via: "api_key"},
		{name: "prefix and via", prefix: "user.", via: "http", want: []int64{1, 9, 11}},
		{name: "action and prefix", action: "user.login", prefix: "user.", want: []int64{1}},
		{name: "action outside prefix", action: "jobs.run", prefix: "user."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recs, err := s.Query(t.Context(), auditchain.Filter{Action: tt.action, ActionPrefix: tt.prefix, Via: tt.via})
			if err != nil {
				t.Fatal(err)
			}
			if got := seqs(auditchain.Page{Records: recs}); !slices.Equal(got, tt.want) {
				t.Fatalf("Query = %v, want %v", got, tt.want)
			}
			o := auditchain.ListOptions{Action: tt.action, ActionPrefix: tt.prefix, Via: tt.via, Oldest: true, Limit: 2}
			if got, _ := listAll(t, s, o); !slices.Equal(got, tt.want) {
				t.Fatalf("List oldest = %v, want %v", got, tt.want)
			}
			o.Oldest = false
			want := slices.Clone(tt.want)
			slices.Reverse(want)
			if got, _ := listAll(t, s, o); !slices.Equal(got, want) {
				t.Fatalf("List newest = %v, want %v", got, want)
			}
		})
	}
}

// Cursors and AfterSeq page through a filtered listing without losing or
// repeating events.
func TestPagingWithPrefixAndVia(t *testing.T) {
	t.Parallel()
	s := fillChannels(t)
	got, pages := listAll(t, s, auditchain.ListOptions{ActionPrefix: "user.", Via: "http", Limit: 1})
	if want := []int64{11, 9, 1}; !slices.Equal(got, want) || pages != 3 {
		t.Fatalf("List = %v in %d pages, want %v in 3", got, pages, want)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{ActionPrefix: "user.", Via: "http", AfterSeq: 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := seqs(auditchain.Page{Records: recs}); !slices.Equal(got, []int64{9}) {
		t.Fatalf("Query after 1 = %v, want [9]", got)
	}
}

// A user-added index on via is allowed by Verify and does not change results.
func TestViaIndex(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 0)
	exec(t, db, "CREATE INDEX audit_events_via ON audit_events (via, at)")
	if err := auditchain.Verify(t.Context(), db.Read()); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		e := event(i)
		e.Meta = audit.Meta{Via: "http"}
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := listAll(t, s, auditchain.ListOptions{Via: "http", Limit: 2}); !slices.Equal(got, []int64{3, 2, 1}) {
		t.Fatalf("List = %v", got)
	}
}
