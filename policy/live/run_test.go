package live_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/policy/live"
)

// start runs v in the bubble until the test ends.
func start(t *testing.T, v *live.Value[string]) (stop func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- v.Run(ctx) }()

	synctest.Wait()

	return func() {
		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run() = %v, want context.Canceled", err)
		}
	}
}

func gaps(times []time.Time) []time.Duration {
	var d []time.Duration
	for i := 1; i < len(times); i++ {
		d = append(d, times[i].Sub(times[i-1]))
	}

	return d
}

// With every hint lost, a change is picked up within one interval.
func TestRunConvergesWithoutKicks(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r1", "one")

		v := newValue(t, src.load, live.WithInterval(10*time.Second), live.WithRand(func() float64 { return 0 }))
		stop := start(t, v)
		defer stop()

		wantValue(t, v, "one")
		src.set(2, "r2", "two")
		time.Sleep(10*time.Second - time.Nanosecond)
		synctest.Wait()
		wantValue(t, v, "one")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		wantValue(t, v, "two")
	})
}

func TestRunIntervalJitter(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r1", "one")

		// The default interval is a quarter of the maximum age.
		v := newValue(t, src.load, live.WithRand(func() float64 { return 0.5 }))
		stop := start(t, v)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		stop()

		want := []time.Duration{13500 * time.Millisecond, 13500 * time.Millisecond}
		if got := gaps(src.times()); !slices.Equal(got, want) {
			t.Errorf("waits = %v, want %v", got, want)
		}
	})
}

// A kick loads at once; one that arrives during a load causes another, since
// that load may have read the source before the change.
func TestKick(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r1", "one")

		release := make(chan struct{})
		slow := false
		v := newValue(t, func(ctx context.Context, have uint64) (live.Snapshot[string], error) {
			snap, err := src.load(ctx, have)
			if slow {
				slow = false
				<-release
			}

			return snap, err
		})
		stop := start(t, v)
		defer stop()

		src.set(2, "r2", "two")
		slow = true

		v.Kick()
		synctest.Wait()

		src.set(3, "r3", "three")
		v.Kick()
		v.Kick()
		close(release)
		synctest.Wait()

		wantValue(t, v, "three")

		if got := src.count(); got != 3 {
			t.Errorf("loads = %d, want 3", got)
		}
	})
}

// Failed loads back off up to the interval, the value goes stale at the
// maximum age, and the first good load serves it again.
func TestRunBackoffAndStaleness(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r1", "one")

		v := newValue(t, src.load, live.WithRand(func() float64 { return 0 }))
		stop := start(t, v)
		defer stop()

		src.fail(errors.New("down"))
		time.Sleep(time.Minute)
		synctest.Wait()
		wantValue(t, v, "one")
		time.Sleep(time.Second)
		synctest.Wait()

		// Read before Get, which kicks Run on finding the value stale.
		loads := src.times()

		if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
			t.Errorf("Get() error = %v, want ErrStale", err)
		}

		// With a rand of 0 the refresh waits are 15s and the retries 1s,
		// 2s, 4s, 8s, then the interval.
		want := []time.Duration{
			15 * time.Second, time.Second, 2 * time.Second, 4 * time.Second,
			8 * time.Second, 15 * time.Second, 15 * time.Second,
		}

		if got := gaps(loads); !slices.Equal(got, want) {
			t.Errorf("waits = %v, want %v", got, want)
		}

		src.set(2, "r2", "two")
		v.Kick()
		synctest.Wait()
		wantValue(t, v, "two")
	})
}

// Callers that arrive during a load wait for the next one, which they share,
// so each sees every change made before its call. The loader is never called
// concurrently.
func TestGetFreshSeesChangesBeforeTheCall(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r1", "one")

		var (
			mu           sync.Mutex
			active, peak int
		)

		v := newValue(t, func(ctx context.Context, have uint64) (live.Snapshot[string], error) {
			mu.Lock()
			active++
			peak = max(peak, active)
			mu.Unlock()

			snap, err := src.load(ctx, have)
			time.Sleep(time.Second)

			mu.Lock()
			active--
			mu.Unlock()

			return snap, err
		})

		var wg sync.WaitGroup

		get := func(want string) {
			wg.Go(func() {
				got, err := v.GetFresh(t.Context(), 0)
				if err != nil || got.Value != want {
					t.Errorf("GetFresh() = %q, %v; want %q", got.Value, err, want)
				}
			})
		}

		get("one")
		synctest.Wait()
		src.set(2, "r2", "two")

		for range 20 {
			get("two")
		}

		// Only the first caller may get "one": its load read the source
		// before the change. The other twenty share the second load.
		wg.Wait()

		if src.count() != 2 || peak != 1 {
			t.Errorf("loads = %d, concurrent = %d; want 2, 1", src.count(), peak)
		}
	})
}
