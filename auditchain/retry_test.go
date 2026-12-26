package auditchain_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// busyStore returns a Store over n events whose next commit of the
// transaction named by arm fails as busy, once. retries counts the retries.
func busyStore(t *testing.T, n int) (s *auditchain.Store, arm func(name string), retries *atomic.Int64) {
	t.Helper()
	var target atomic.Pointer[string]
	retries = new(atomic.Int64)
	db := sqlitetest.Open(t,
		sqlitetest.CommitFault(func(name string) error {
			if want := target.Load(); want != nil && *want == name && target.CompareAndSwap(want, nil) {
				return sqlitetest.Busy()
			}
			return nil
		}),
		sqlitetest.BusyRetry(func(string, int, error) { retries.Add(1) }),
	)
	s, err := auditchain.New(t.Context(), db, auditchain.WithClock(func() time.Time { return epoch }))
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := s.Write(t.Context(), event(i)); err != nil {
			t.Fatal(err)
		}
	}
	return s, func(name string) { target.Store(&name) }, retries
}

func TestBusyRetryStartsAfresh(t *testing.T) {
	t.Parallel()
	const n = 3
	tests := []struct {
		name  string
		tx    string
		count func(t *testing.T, s *auditchain.Store) int64
		want  int64
	}{
		{"verify", "auditchain.verify", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			res := verify(t, s)
			if !res.OK || res.HeadSeq != n || len(res.HeadHash) == 0 {
				t.Errorf("Verify = %+v", res)
			}
			return res.Events
		}, n},
		{"query", "auditchain.query", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			recs, err := s.Query(t.Context(), auditchain.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			return int64(len(recs))
		}, n},
		{"list", "auditchain.list", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			p, err := s.List(t.Context(), auditchain.ListOptions{Limit: n})
			if err != nil {
				t.Fatal(err)
			}
			if p.NextCursor != "" {
				t.Errorf("NextCursor = %q, want none", p.NextCursor)
			}
			return int64(len(p.Records))
		}, n},
		{"write", "auditchain.write", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			if err := s.Write(t.Context(), event(n)); err != nil {
				t.Fatal(err)
			}
			return verify(t, s).Events
		}, n + 1},
		{"prune preview", "auditchain.prune_preview", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			events, _, err := s.PrunePreview(t.Context(), epoch.Add(24*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			return events
		}, n - 1},
		{"size", "auditchain.size", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			events, _, err := s.Size(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return events
		}, n},
		{"prune", "auditchain.prune", func(t *testing.T, s *auditchain.Store) int64 {
			t.Helper()
			deleted, err := s.Prune(t.Context(), epoch.Add(24*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if res := verify(t, s); !res.OK || res.Events != 2 {
				t.Errorf("Verify = %+v, want the newest event and audit.pruned", res)
			}
			return deleted
		}, n - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, arm, retries := busyStore(t, n)
			arm(tt.tx)
			if got := tt.count(t, s); got != tt.want {
				t.Errorf("count = %d, want %d", got, tt.want)
			}
			if got := retries.Load(); got != 1 {
				t.Errorf("retries = %d, want 1", got)
			}
		})
	}
}
