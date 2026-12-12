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

func TestMemoryStorePrune(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := newClock().Now()
	var s ratelimit.MemoryStore
	if n := s.Prune(now); n != 0 {
		t.Fatalf("Prune on empty store = %d", n)
	}
	_ = s.Put(ctx, "old", ratelimit.BackoffState{Failures: 1, LastFailure: now.Add(-2 * time.Hour)})
	_ = s.Put(ctx, "edge", ratelimit.BackoffState{Failures: 1, LastFailure: now.Add(-time.Hour)})
	_ = s.Put(ctx, "new", ratelimit.BackoffState{Failures: 1, LastFailure: now})
	if n := s.Prune(now.Add(-time.Hour)); n != 1 {
		t.Fatalf("Prune = %d; want 1", n)
	}
	for key, want := range map[string]bool{"old": false, "edge": true, "new": true} {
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
	if err := s.Put(ctx, "k", ratelimit.BackoffState{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Put = %v", err)
	}
	if err := s.Delete(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete = %v", err)
	}
}
