package clock_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

var start = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func TestFakeZeroValue(t *testing.T) {
	t.Parallel()

	var f clock.Fake
	if got := f.Now(); !got.IsZero() || got.Location() != time.UTC {
		t.Fatalf("zero Fake Now() = %v, want the zero time in UTC", got)
	}

	ch := f.After(time.Second)
	f.Advance(time.Second)

	if got, want := <-ch, (time.Time{}).Add(time.Second); got != want {
		t.Errorf("After sent %v, want %v", got, want)
	}
}

func TestNewFakeUTC(t *testing.T) {
	t.Parallel()

	east := time.FixedZone("UTC+2", 2*60*60)
	f := clock.NewFake(time.Date(2026, 3, 1, 14, 0, 0, 0, east))

	if got := f.Now(); got != start {
		t.Errorf("Now() = %v, want %v", got, start)
	}

	f.Set(time.Date(2026, 3, 1, 15, 0, 0, 0, east))

	if got, want := f.Now(), start.Add(time.Hour); got != want {
		t.Errorf("after Set, Now() = %v, want %v", got, want)
	}

	f2 := clock.NewFake(time.Now())
	if got := f2.Now(); got != got.Round(0) {
		t.Errorf("NewFake(time.Now()).Now() = %v carries a monotonic reading", got)
	}
}

func TestFakeTimers(t *testing.T) {
	t.Parallel()

	type step struct {
		advance time.Duration // used when set is zero
		set     time.Time
		fired   []int // indexes into timers, in firing order
	}

	tests := []struct {
		name   string
		timers []time.Duration
		steps  []step
	}{
		{
			name:   "not yet due",
			timers: []time.Duration{time.Minute},
			steps:  []step{{advance: time.Minute - time.Nanosecond}},
		},
		{
			name:   "due exactly at deadline",
			timers: []time.Duration{time.Minute},
			steps:  []step{{advance: time.Minute, fired: []int{0}}},
		},
		{
			name:   "fires in deadline order",
			timers: []time.Duration{3 * time.Second, time.Second, 2 * time.Second},
			steps:  []step{{advance: time.Hour, fired: []int{1, 2, 0}}},
		},
		{
			name:   "equal deadlines fire in creation order",
			timers: []time.Duration{time.Second, time.Second, time.Second},
			steps:  []step{{advance: time.Second, fired: []int{0, 1, 2}}},
		},
		{
			name:   "fires across several advances",
			timers: []time.Duration{time.Second, 5 * time.Second, 3 * time.Second},
			steps: []step{
				{advance: 2 * time.Second, fired: []int{0}},
				{advance: 2 * time.Second, fired: []int{2}},
				{advance: 2 * time.Second, fired: []int{1}},
				{advance: time.Hour},
			},
		},
		{
			name:   "moving back fires nothing",
			timers: []time.Duration{time.Second},
			steps: []step{
				{advance: -time.Hour},
				{set: start.Add(-time.Minute)},
				{set: start.Add(time.Second), fired: []int{0}},
			},
		},
		{
			name:   "set jumps forward",
			timers: []time.Duration{time.Hour, 48 * time.Hour},
			steps:  []step{{set: start.Add(24 * time.Hour), fired: []int{0}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := clock.NewFake(start)

			chans := make([]<-chan time.Time, len(tt.timers))
			for i, d := range tt.timers {
				chans[i] = f.After(d)
			}

			if got := f.Waiters(); got != len(tt.timers) {
				t.Fatalf("Waiters() = %d, want %d", got, len(tt.timers))
			}

			pending := len(tt.timers)
			for si, s := range tt.steps {
				if s.set.IsZero() {
					f.Advance(s.advance)
				} else {
					f.Set(s.set)
				}

				for _, i := range s.fired {
					select {
					case got := <-chans[i]:
						if want := start.Add(tt.timers[i]); got != want {
							t.Errorf("step %d: timer %d sent %v, want its deadline %v", si, i, got, want)
						}
					default:
						t.Errorf("step %d: timer %d did not fire", si, i)
					}
				}

				pending -= len(s.fired)
				if got := f.Waiters(); got != pending {
					t.Errorf("step %d: Waiters() = %d, want %d", si, got, pending)
				}

				for i, ch := range chans {
					select {
					case got := <-ch:
						t.Errorf("step %d: timer %d fired unexpectedly with %v", si, i, got)
					default:
					}
				}
			}
		})
	}
}

func TestFakeAfterNonPositive(t *testing.T) {
	t.Parallel()

	for _, d := range []time.Duration{0, -time.Second} {
		f := clock.NewFake(start)

		select {
		case got := <-f.After(d):
			if got != start {
				t.Errorf("After(%v) sent %v, want %v", d, got, start)
			}
		default:
			t.Errorf("After(%v) did not fire at once", d)
		}

		if got := f.Waiters(); got != 0 {
			t.Errorf("After(%v): Waiters() = %d, want 0", d, got)
		}
	}
}

func TestFakeAwaitWaiters(t *testing.T) {
	t.Parallel()

	t.Run("already pending", func(t *testing.T) {
		t.Parallel()

		f := clock.NewFake(start)
		f.After(time.Second)

		for _, n := range []int{-1, 0, 1} {
			if err := f.AwaitWaiters(t.Context(), n); err != nil {
				t.Errorf("AwaitWaiters(%d) = %v, want nil", n, err)
			}
		}
	})

	t.Run("context ends", func(t *testing.T) {
		t.Parallel()

		f := clock.NewFake(start)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := f.AwaitWaiters(ctx, 1)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("AwaitWaiters() = %v, want context.Canceled", err)
		}
	})

	t.Run("woken by After", func(t *testing.T) {
		t.Parallel()

		f := clock.NewFake(start)
		done := make(chan error, 1)

		go func() { done <- f.AwaitWaiters(t.Context(), 2) }()

		f.After(time.Second)
		f.After(time.Minute)

		if err := <-done; err != nil {
			t.Fatalf("AwaitWaiters() = %v", err)
		}
	})

	t.Run("survives firing in between", func(t *testing.T) {
		t.Parallel()

		f := clock.NewFake(start)
		done := make(chan error, 1)

		go func() { done <- f.AwaitWaiters(t.Context(), 1) }()

		<-f.After(0)
		f.Advance(time.Hour) // nothing pending: only wakes the waiter
		f.After(time.Second)

		if err := <-done; err != nil {
			t.Fatalf("AwaitWaiters() = %v", err)
		}
	})
}

// TestFakeConcurrent runs workers that wait on the fake while the test
// advances it; run with -race.
func TestFakeConcurrent(t *testing.T) {
	t.Parallel()

	const (
		workers = 8
		rounds  = 50
	)

	f := clock.NewFake(start)

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for r := range rounds {
				d := time.Duration(w%3+1) * time.Second
				before := f.Now()
				got := <-f.After(d)

				if got.Before(before.Add(d)) || got.After(f.Now()) {
					t.Errorf("worker %d round %d: got %v, want between %v and now", w, r, got, before.Add(d))
				}
			}
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		wg.Wait()
		cancel()
	}()

	// Advance whenever a worker waits, until all workers are done.
	for f.AwaitWaiters(ctx, 1) == nil {
		f.Advance(time.Second)
	}

	if got := f.Waiters(); got != 0 {
		t.Errorf("Waiters() = %d after all workers finished", got)
	}
}

func BenchmarkFakeAfterAdvance(b *testing.B) {
	f := clock.NewFake(start)
	for b.Loop() {
		ch := f.After(time.Second)
		f.Advance(time.Second)
		<-ch
	}
}

// An abandoned timer cannot be seen by the fake: Waiters keeps counting it
// until it fires (documented in docs/testing.md).
func TestFakeWaitersCountAbandonedTimers(t *testing.T) {
	t.Parallel()

	f := clock.NewFake(start)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		select {
		case <-f.After(time.Hour):
		case <-ctx.Done():
		}
	}()

	if err := f.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}

	cancel()
	<-done

	if got := f.Waiters(); got != 1 {
		t.Fatalf("Waiters() after abandoning the timer = %d, want 1", got)
	}

	f.Advance(time.Hour)

	if got := f.Waiters(); got != 0 {
		t.Fatalf("Waiters() after the deadline = %d, want 0", got)
	}
}
