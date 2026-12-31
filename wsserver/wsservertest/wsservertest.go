package wsservertest

import (
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/wsserver"
)

// Run checks a ticket store. newStore returns an empty store; Run calls it
// once per subtest, possibly in parallel. A store that drops expired records
// by itself must keep them for the length of the test.
func Run(t *testing.T, newStore func(t *testing.T) wsserver.TicketStore) {
	t.Helper()
	record := func(name string, ttl time.Duration) wsserver.TicketRecord {
		return wsserver.TicketRecord{
			Digest:    sha256.Sum256([]byte(name)),
			Subject:   wsserver.Subject{UserID: "user-" + name, SessionID: "ses-" + name, Resource: "res-" + name},
			ExpiresAt: time.Now().Add(ttl).Truncate(time.Millisecond),
		}
	}
	same := func(t *testing.T, got, want wsserver.TicketRecord) {
		t.Helper()
		if got.Digest != want.Digest || got.Subject != want.Subject || !got.ExpiresAt.Equal(want.ExpiresAt) {
			t.Errorf("Take = %+v, want %+v", got, want)
		}
	}
	put := func(t *testing.T, s wsserver.TicketStore, r wsserver.TicketRecord) {
		t.Helper()
		if err := s.Put(t.Context(), r); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	take := func(t *testing.T, s wsserver.TicketStore, want wsserver.TicketRecord) {
		t.Helper()
		got, err := s.Take(t.Context(), want.Digest)
		if err != nil {
			t.Fatalf("Take: %v", err)
		}
		same(t, got, want)
	}
	gone := func(t *testing.T, s wsserver.TicketStore, digest [32]byte) {
		t.Helper()
		if _, err := s.Take(t.Context(), digest); !errors.Is(err, wsserver.ErrTicketNotFound) {
			t.Errorf("Take of an absent record = %v, want ErrTicketNotFound", err)
		}
	}

	t.Run("take once", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		a, b := record("a", time.Minute), record("b", time.Minute)
		gone(t, s, a.Digest)
		put(t, s, a)
		put(t, s, b)
		take(t, s, a)
		gone(t, s, a.Digest)
		take(t, s, b)
	})

	t.Run("expired records are returned", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := record("old", -time.Minute)
		put(t, s, r)
		take(t, s, r)
	})

	t.Run("one winner", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := record("contested", time.Minute)
		put(t, s, r)
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			winner int
		)
		for range 32 {
			wg.Go(func() {
				_, err := s.Take(t.Context(), r.Digest)
				switch {
				case err == nil:
					mu.Lock()
					winner++
					mu.Unlock()
				case !errors.Is(err, wsserver.ErrTicketNotFound):
					t.Errorf("Take: %v", err)
				}
			})
		}
		wg.Wait()
		if winner != 1 {
			t.Errorf("%d calls got the record, want 1", winner)
		}
	})
}
