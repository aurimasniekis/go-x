package ratelimit_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// state returns the stored state of key, or fails the test.
func state(tb testing.TB, s ratelimit.BackoffStore, key string) ratelimit.BackoffState {
	tb.Helper()
	st, _, err := s.Get(tb.Context(), key)
	if err != nil {
		tb.Fatalf("Get(%q) = %v", key, err)
	}
	return st
}

func mustAttempt(tb testing.TB, b *ratelimit.Backoff, keys ...string) *ratelimit.BackoffAttempt {
	tb.Helper()
	a, err := b.Attempt(tb.Context(), keys...)
	if err != nil {
		tb.Fatalf("Attempt(%q) = %v", keys, err)
	}
	return a
}

func TestBackoffAttemptSequence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := newClock()
	store := ratelimit.NewMemoryStore()
	b := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
	keys := []string{"acct", "ip"}

	for i := range 4 {
		a := mustAttempt(t, b, keys...)
		if !a.Allowed || a.RetryAfter != 0 {
			t.Fatalf("attempt %d = %+v; want allowed", i+1, a)
		}
		if err := a.Fail(ctx); err != nil {
			t.Fatal(err)
		}
	}
	a := mustAttempt(t, b, keys...)
	if a.Allowed || a.RetryAfter != time.Second {
		t.Fatalf("fifth attempt = %v, %v; want refused, 1s", a.Allowed, a.RetryAfter)
	}
	if st := state(t, store, "acct"); st.Failures != 4 || st.Pending != 0 {
		t.Fatalf("refused attempt changed the state: %+v", st)
	}
	if err := a.Fail(ctx); err != nil || state(t, store, "acct").Failures != 4 {
		t.Fatalf("Fail on a refused attempt = %v and changed the count", err)
	}

	clk.Advance(time.Second)
	a = mustAttempt(t, b, keys...)
	if !a.Allowed {
		t.Fatalf("attempt after the delay = %+v; want allowed", a)
	}
	// While it is in progress, the attempt counts as the fifth failure.
	if blocked, retry, _ := b.Blocked(ctx, "ip"); !blocked || retry != 2*time.Second {
		t.Fatalf("Blocked during the attempt = %v, %v; want true, 2s", blocked, retry)
	}
	if err := a.Succeed(ctx, "acct"); err != nil {
		t.Fatal(err)
	}
	if err := a.Fail(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.Get(ctx, "acct"); ok {
		t.Fatal("Succeed did not reset the account key")
	}
	if st := state(t, store, "ip"); st.Failures != 4 || st.Pending != 0 {
		t.Fatalf("ip state after a success = %+v; want 4 failures, none pending", st)
	}
	// The success did not move the network's last failure, so it is not
	// blocked again.
	if blocked, _, _ := b.Blocked(ctx, "ip"); blocked {
		t.Fatal("a success blocked the network key")
	}
}

func TestBackoffAttemptDuplicateKeys(t *testing.T) {
	t.Parallel()
	store := ratelimit.NewMemoryStore()
	b := ratelimit.NewBackoff(store, ratelimit.WithClock(newClock().Now))
	a := mustAttempt(t, b, "k", "k")
	if st := state(t, store, "k"); st.Pending != 1 {
		t.Fatalf("Pending = %d; want 1", st.Pending)
	}
	_ = a.Fail(t.Context())
	if st := state(t, store, "k"); st.Failures != 1 || st.Pending != 0 {
		t.Fatalf("state = %+v; want one failure", st)
	}
}

// TestBackoffAttemptParallel starts many attempts for one key at the same
// instant and resolves none until all have returned: no more may be
// allowed than sequential attempts would be.
func TestBackoffAttemptParallel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(ctx context.Context, b *ratelimit.Backoff, clk *fakeClock)
		keys  func(i int) []string
		most  int
	}{
		{
			name:  "fresh key",
			setup: func(context.Context, *ratelimit.Backoff, *fakeClock) {},
			keys:  func(int) []string { return []string{"ip"} },
			most:  ratelimit.DefaultFree + 1,
		},
		{
			name: "network key just unblocked, one account each",
			setup: func(ctx context.Context, b *ratelimit.Backoff, clk *fakeClock) {
				for range ratelimit.DefaultFree + 1 {
					_ = b.Fail(ctx, "ip")
				}
				clk.Advance(time.Second)
			},
			keys: func(i int) []string { return []string{fmt.Sprintf("acct-%d", i), "ip"} },
			most: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newClock()
			store := ratelimit.NewMemoryStore()
			// Two Backoffs on one store stand for two instances.
			b1 := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
			b2 := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
			tt.setup(t.Context(), b1, clk)
			before := state(t, store, "ip").Failures

			const n = 50
			attempts := make([]*ratelimit.BackoffAttempt, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					b := b1
					if i%2 == 1 {
						b = b2
					}
					attempts[i] = mustAttempt(t, b, tt.keys(i)...)
				})
			}
			wg.Wait()
			allowed := 0
			for _, a := range attempts {
				if a.Allowed {
					allowed++
				}
			}
			if allowed > tt.most {
				t.Fatalf("%d of %d parallel attempts allowed; want at most %d", allowed, n, tt.most)
			}
			for _, a := range attempts {
				if err := a.Fail(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if st := state(t, store, "ip"); st.Failures != before+allowed || st.Pending != 0 {
				t.Fatalf("ip state = %+v; want %d failures, none pending", st, before+allowed)
			}
		})
	}
}

// racingStore, once armed, records another attempt for the same key just
// before the next Update it sees, as a parallel request between Attempt's
// read and its write would.
type racingStore struct {
	ratelimit.MemoryStore
	armed bool
}

func (s *racingStore) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	if s.armed {
		s.armed = false
		_, _ = s.MemoryStore.Update(ctx, key, u)
	}
	return s.MemoryStore.Update(ctx, key, u)
}

func TestBackoffAttemptRace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := newClock()
	store := &racingStore{}
	b := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
	for range ratelimit.DefaultFree {
		_ = b.Fail(ctx, "k")
	}
	clk.Advance(time.Hour)
	store.armed = true
	a := mustAttempt(t, b, "k")
	if a.Allowed || a.RetryAfter != time.Second {
		t.Fatalf("Attempt behind a parallel one = %v, %v; want refused, 1s", a.Allowed, a.RetryAfter)
	}
	if st := state(t, store, "k"); st.Pending != 1 {
		t.Fatalf("Pending = %d; want 1 (only the parallel attempt)", st.Pending)
	}
}

// hookStore runs hook once, just before the next Update it sees.
type hookStore struct {
	ratelimit.MemoryStore
	hook func(ctx context.Context, s *ratelimit.MemoryStore, key string, u ratelimit.BackoffUpdate)
}

func (s *hookStore) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	if h := s.hook; h != nil {
		s.hook = nil
		h(ctx, &s.MemoryStore, key, u)
	}
	return s.MemoryStore.Update(ctx, key, u)
}

// TestBackoffAttemptWithdrawnRace is the regression test for an attempt
// that is fooled when, between its read and its update, another attempt
// starts and an earlier one is withdrawn: the failure and pending counts
// then add up as before, but a new attempt did get in.
func TestBackoffAttemptWithdrawnRace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := newClock()
	store := &hookStore{}
	b := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
	for range ratelimit.DefaultFree {
		_ = b.Fail(ctx, "k")
	}
	inflight := mustAttempt(t, b, "k") // the attacker's own login, still in flight
	if !inflight.Allowed {
		t.Fatal("the in-flight attempt was refused")
	}
	clk.Advance(time.Hour) // longer than the current delay
	store.hook = func(ctx context.Context, s *ratelimit.MemoryStore, key string, u ratelimit.BackoffUpdate) {
		_, _ = s.Update(ctx, key, u) // another attempt starts...
		_ = inflight.Succeed(ctx)    // ...and the in-flight one is withdrawn
	}
	a := mustAttempt(t, b, "k")
	if a.Allowed || a.RetryAfter != time.Second {
		t.Fatalf("Attempt after a start and a withdraw = %v, %v; want refused, 1s", a.Allowed, a.RetryAfter)
	}
	if st := state(t, store, "k"); st.Pending != 1 || st.Started != 3 {
		t.Fatalf("state = %+v; want 1 pending (the other attempt) and 3 started", st)
	}
}

// TestBackoffAttemptAbandoned checks that an attempt never resolved counts
// as one failure at the time it started and does not block for longer.
func TestBackoffAttemptAbandoned(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := newClock()
	store := ratelimit.NewMemoryStore()
	b := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
	for range ratelimit.DefaultFree {
		_ = b.Fail(ctx, "k")
	}
	mustAttempt(t, b, "k") // never resolved
	if blocked, retry, _ := b.Blocked(ctx, "k"); !blocked || retry != time.Second {
		t.Fatalf("Blocked = %v, %v; want true, 1s", blocked, retry)
	}
	clk.Advance(time.Second)
	if a := mustAttempt(t, b, "k"); !a.Allowed {
		t.Fatal("an abandoned attempt blocked the key past its delay")
	}
	clk.Advance(ratelimit.DefaultDecay)
	if a := mustAttempt(t, b, "k"); !a.Allowed {
		t.Fatal("abandoned attempts not forgotten after the decay")
	}
	if st := state(t, store, "k"); st.Failures != 0 || st.Pending != 1 {
		t.Fatalf("state after the decay = %+v; want a fresh count", st)
	}
}

func TestBackoffAttemptErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t.Run("read", func(t *testing.T) {
		t.Parallel()
		a, err := ratelimit.NewBackoff(failingStore{}).Attempt(ctx, "k")
		if a.Allowed || !errors.Is(err, errStore) {
			t.Fatalf("Attempt = %+v, %v; want refused and the store error", a, err)
		}
	})
	t.Run("write withdraws earlier keys", func(t *testing.T) {
		t.Parallel()
		store := &writeFailingStore{bad: "ip"}
		a, err := ratelimit.NewBackoff(store).Attempt(ctx, "acct", "ip")
		if a.Allowed || !errors.Is(err, errStore) {
			t.Fatalf("Attempt = %+v, %v; want refused and the store error", a, err)
		}
		if st, _, _ := store.Get(ctx, "acct"); st.Pending != 0 {
			t.Fatalf("acct Pending = %d; want 0 (withdrawn)", st.Pending)
		}
	})
	t.Run("resolve", func(t *testing.T) {
		t.Parallel()
		store := &writeFailingStore{bad: "none"}
		b := ratelimit.NewBackoff(store)
		a, _ := b.Attempt(ctx, "k")
		store.bad = "k"
		if err := a.Fail(ctx); !errors.Is(err, errStore) {
			t.Errorf("Fail = %v; want the store error", err)
		}
		store.bad = "none"
		a, _ = b.Attempt(ctx, "j")
		store.bad = "j"
		if err := a.Succeed(ctx, "j"); !errors.Is(err, errStore) {
			t.Errorf("Succeed = %v; want the store errors", err)
		}
	})
}
