package ratelimit

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestMemoryBounded checks that key floods never grow the maps of a Bucket
// or a Window past their limit, and that Locks drops released keys.
func TestMemoryBounded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	b := NewBucket(1, 1, WithMaxKeys(50), WithClock(clock))
	w := NewWindow(1, time.Minute, WithMaxKeys(50), WithClock(clock))
	for i := range 10_000 {
		key := fmt.Sprintf("k%d", i)
		b.Allow(key)
		w.Allow(key)
		if i%1000 == 0 {
			now = now.Add(2 * time.Minute)
		}
		if len(b.keys) > 50 || len(w.keys) > 50 {
			t.Fatalf("after %d keys: bucket tracks %d, window %d; limit 50", i+1, len(b.keys), len(w.keys))
		}
	}

	var l Locks
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			unlock, err := l.Lock(t.Context(), fmt.Sprintf("k%d", i%10))
			if err == nil {
				unlock()
			}
		})
	}
	wg.Wait()
	if len(l.m) != 0 {
		t.Fatalf("Locks keeps %d released keys", len(l.m))
	}
}

// TestSweepIsRateLimited checks that a full map is swept at most once per
// sweepInterval, so a flood of new keys costs O(1) per request.
func TestSweepIsRateLimited(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b := NewBucket(1, 1, WithMaxKeys(1), WithClock(func() time.Time { return now }))
	b.Allow("a")
	b.Allow("b") // sweeps: a is still empty, b overflows
	first := b.lastSweep
	now = now.Add(sweepInterval / 2)
	b.Allow("c")
	if !b.lastSweep.Equal(first) {
		t.Fatal("swept again within sweepInterval")
	}
	now = now.Add(sweepInterval)
	if ok, _ := b.Allow("d"); !ok {
		t.Fatal("d refused after a refilled and could be swept")
	}
	if _, ok := b.keys["d"]; !ok {
		t.Fatal("d not tracked after the sweep freed a slot")
	}
}

func TestDurationOf(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   float64
		want time.Duration
	}{
		{-1, 0},
		{0, 0},
		{1e-10, 1},
		{0.25, 250 * time.Millisecond},
		{1e300, Forever},
	}
	for _, tt := range tests {
		if got := durationOf(tt.in); got != tt.want {
			t.Errorf("durationOf(%v) = %v; want %v", tt.in, got, tt.want)
		}
	}
}
