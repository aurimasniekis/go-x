package ratelimit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/ratelimit/ratelimittest"
)

func TestMemoryStoreZeroValueConformance(t *testing.T) {
	t.Parallel()
	ratelimittest.TestBackoffStore(t, func(*testing.T) ratelimit.BackoffStore {
		return new(ratelimit.MemoryStore)
	})
}

func TestBackoffUpdateApply(t *testing.T) {
	t.Parallel()
	t0 := newClock().Now()
	t1 := t0.Add(time.Minute)
	cutoff := t0.Add(-time.Hour)
	cur := ratelimit.BackoffState{Failures: 2, LastFailure: t0, Pending: 1, LastAttempt: t0, Started: 3}
	tests := []struct {
		name  string
		cur   ratelimit.BackoffState
		found bool
		u     ratelimit.BackoffUpdate
		want  ratelimit.BackoffState
	}{
		{
			name: "new key, failure",
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Failures: 1},
			want: ratelimit.BackoffState{Failures: 1, LastFailure: t1, LastAttempt: t1},
		},
		{
			name: "new key, withdraw floors at zero",
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Pending: -1},
			want: ratelimit.BackoffState{LastFailure: t1, LastAttempt: t1},
		},
		{
			name: "failure", cur: cur, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Failures: 1},
			want: ratelimit.BackoffState{Failures: 3, LastFailure: t1, Pending: 1, LastAttempt: t0, Started: 3},
		},
		{
			name: "attempt", cur: cur, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Pending: 1},
			want: ratelimit.BackoffState{Failures: 2, LastFailure: t0, Pending: 2, LastAttempt: t1, Started: 4},
		},
		{
			name: "attempt resolved as failure", cur: cur, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Failures: 1, Pending: -1},
			want: ratelimit.BackoffState{Failures: 3, LastFailure: t1, LastAttempt: t0, Started: 3},
		},
		{
			name: "attempt withdrawn keeps the times", cur: cur, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Pending: -1},
			want: ratelimit.BackoffState{Failures: 2, LastFailure: t0, LastAttempt: t0, Started: 3},
		},
		{
			name: "earlier time never moves a time back", cur: cur, found: true,
			u:    ratelimit.BackoffUpdate{Now: t0.Add(-time.Second), ForgetBefore: cutoff, Failures: 1, Pending: 1},
			want: ratelimit.BackoffState{Failures: 3, LastFailure: t0, Pending: 2, LastAttempt: t0, Started: 4},
		},
		{
			name: "decayed state starts fresh", cur: cur, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: t0, Failures: 1},
			want: ratelimit.BackoffState{Failures: 1, LastFailure: t1, LastAttempt: t1},
		},
		{
			name: "recent attempt keeps an old failure",
			cur:  ratelimit.BackoffState{Failures: 2, LastFailure: t0, LastAttempt: t1}, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: t0, Failures: 1},
			want: ratelimit.BackoffState{Failures: 3, LastFailure: t1, LastAttempt: t1},
		},
		{
			name: "negative stored counts read as zero",
			cur:  ratelimit.BackoffState{Failures: -7, LastFailure: t0, Pending: -3, LastAttempt: t0}, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Failures: 1},
			want: ratelimit.BackoffState{Failures: 1, LastFailure: t1, LastAttempt: t0},
		},
		{
			name: "negative stored started reads as zero",
			cur:  ratelimit.BackoffState{LastFailure: t0, LastAttempt: t0, Started: -5}, found: true,
			u:    ratelimit.BackoffUpdate{Now: t1, ForgetBefore: cutoff, Pending: 1},
			want: ratelimit.BackoffState{Pending: 1, LastFailure: t0, LastAttempt: t1, Started: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.u.Apply(tt.cur, tt.found); got != tt.want {
				t.Fatalf("Apply = %+v; want %+v", got, tt.want)
			}
		})
	}
}

func TestMemoryStorePrune(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := newClock().Now()
	var s ratelimit.MemoryStore
	if n := s.Prune(now); n != 0 {
		t.Fatalf("Prune on empty store = %d", n)
	}
	fail := func(key string, at time.Time) {
		t.Helper()
		if _, err := s.Update(ctx, key, ratelimit.BackoffUpdate{Now: at, Failures: 1}); err != nil {
			t.Fatal(err)
		}
	}
	fail("old", now.Add(-2*time.Hour))
	fail("edge", now.Add(-time.Hour))
	fail("new", now)
	fail("attempted", now.Add(-2*time.Hour))
	if _, err := s.Update(ctx, "attempted", ratelimit.BackoffUpdate{Now: now, Pending: 1}); err != nil {
		t.Fatal(err)
	}
	if n := s.Prune(now.Add(-time.Hour)); n != 1 {
		t.Fatalf("Prune = %d; want 1", n)
	}
	for key, want := range map[string]bool{"old": false, "edge": true, "new": true, "attempted": true} {
		if _, ok, _ := s.Get(ctx, key); ok != want {
			t.Errorf("Get(%q) found = %v; want %v", key, ok, want)
		}
	}
}

func TestMemoryStoreCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var s ratelimit.MemoryStore
	if _, _, err := s.Get(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Errorf("Get = %v", err)
	}
	if _, err := s.Update(ctx, "k", ratelimit.BackoffUpdate{Failures: 1}); !errors.Is(err, context.Canceled) {
		t.Errorf("Update = %v", err)
	}
	if err := s.Reset(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Errorf("Reset = %v", err)
	}
}
