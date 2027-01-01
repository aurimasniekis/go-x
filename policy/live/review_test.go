package live_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/policy/live"
)

// A load abandoned by its canceled caller and ignoring that still fails at its
// timeout, once, so Status shows it and Run backs off.
func TestHungAbandonedLoadIsRecorded(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		v := newValue(t, func(context.Context, uint64) (live.Snapshot[string], error) {
			<-release

			return live.Snapshot[string]{Sequence: 1}, nil
		})

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)

		go func() {
			_, err := v.GetFresh(ctx, 0)
			done <- err
		}()

		synctest.Wait()
		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("GetFresh() error = %v, want context.Canceled", err)
		}

		stop := start(t, v)
		time.Sleep(time.Minute)
		synctest.Wait()

		if s := v.Status(); !errors.Is(s.LastError, live.ErrLoadTimeout) || s.Failures != 1 {
			t.Errorf("Status() = %+v, want one ErrLoadTimeout", s)
		}

		stop()
		close(release)
	})
}

// A caller that queued behind a slow load runs out of time during the next
// one. That load has its own timeout: it is not canceled and nothing failed.
func TestQueuedCallerDoesNotCancelTheLoad(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calls uint64

		v := newValue(t, func(ctx context.Context, _ uint64) (live.Snapshot[string], error) {
			calls++
			seq := calls

			select {
			case <-time.After(8 * time.Second):
				return live.Snapshot[string]{Value: "v", Sequence: seq}, nil
			case <-ctx.Done():
				return live.Snapshot[string]{}, ctx.Err()
			}
		})

		done := make(chan error, 2)
		get := func() {
			_, err := v.GetFresh(t.Context(), 0)
			done <- err
		}

		go get()
		synctest.Wait()

		go get()

		if err := <-done; err != nil {
			t.Fatalf("first GetFresh() error = %v", err)
		}

		if err := <-done; !errors.Is(err, live.ErrLoadTimeout) {
			t.Fatalf("queued GetFresh() error = %v, want ErrLoadTimeout", err)
		}

		time.Sleep(10 * time.Second)
		synctest.Wait()

		if s := v.Status(); s.Sequence != 2 || s.Failures != 0 || s.LastError != nil {
			t.Errorf("Status() = %+v, want sequence 2 and no failure", s)
		}
	})
}

// A loader that honors the timeout is reported as timed out.
func TestLoadTimeoutWithObedientLoader(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		v := newValue(t, func(ctx context.Context, _ uint64) (live.Snapshot[string], error) {
			<-ctx.Done()

			return live.Snapshot[string]{}, ctx.Err()
		})

		_, err := v.GetFresh(t.Context(), 0)
		synctest.Wait()

		if s := v.Status(); !errors.Is(err, live.ErrLoadTimeout) || !errors.Is(s.LastError, live.ErrLoadTimeout) || s.Failures != 1 {
			t.Errorf("GetFresh() = %v, Status() = %+v; want one ErrLoadTimeout", err, s)
		}
	})
}

type key struct{}

// A load is shared, so it sees no values of the caller that started it.
func TestLoadContextCarriesNoCallerValues(t *testing.T) {
	t.Parallel()

	var got any

	v := newValue(t, func(ctx context.Context, _ uint64) (live.Snapshot[string], error) {
		got = ctx.Value(key{})

		return live.Snapshot[string]{Sequence: 1}, nil
	})

	if _, err := v.GetFresh(context.WithValue(t.Context(), key{}, "tenant-a"), 0); err != nil {
		t.Fatalf("GetFresh: %v", err)
	}

	if got != nil {
		t.Errorf("the loader saw the caller's value %v", got)
	}
}

// A stopped callback gets no more calls, and stopping one, also from inside
// it, does not disturb the others.
func TestOnChangeStop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r", "v")
		v := newValue(t, src.load)

		var once, stopped, kept []uint64

		var stopOnce func()

		v.OnChange(nil)()

		stopOnce = v.OnChange(func(s live.Snapshot[string]) {
			once = append(once, s.Sequence)
			stopOnce()
		})
		stop := v.OnChange(func(s live.Snapshot[string]) { stopped = append(stopped, s.Sequence) })
		v.OnChange(func(s live.Snapshot[string]) { kept = append(kept, s.Sequence) })

		for seq := uint64(1); seq <= 3; seq++ {
			src.set(seq, "r", "v")
			confirm(t, v)
			synctest.Wait()

			if seq == 2 {
				stop()
				stop()
			}
		}

		if !slices.Equal(once, []uint64{1}) || !slices.Equal(stopped, []uint64{1, 2}) ||
			!slices.Equal(kept, []uint64{1, 2, 3}) {
			t.Errorf("calls = %v, %v, %v; want [1], [1 2], [1 2 3]", once, stopped, kept)
		}
	})
}

func TestOnChangeGoexit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r", "v")
		v := newValue(t, src.load)

		var exits int

		var got []uint64

		v.OnChange(func(live.Snapshot[string]) {
			exits++

			runtime.Goexit()
		})
		v.OnChange(func(s live.Snapshot[string]) { got = append(got, s.Sequence) })

		for seq := uint64(1); seq <= 2; seq++ {
			src.set(seq, "r", "v")
			confirm(t, v)
			synctest.Wait()
		}

		if exits != 2 || !slices.Equal(got, []uint64{1, 2}) {
			t.Errorf("exiting callback ran %d times, the other got %v; want 2, [1 2]", exits, got)
		}
	})
}

// Hints do not make Run hammer a failing source.
func TestKickKeepsTheFirstBackoffStep(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.fail(errors.New("down"))

		v := newValue(t, src.load, live.WithRand(func() float64 { return 0 }))
		stop := start(t, v)
		defer stop()

		for load := 1; load <= 3; load++ {
			v.Kick()
			time.Sleep(time.Second - time.Nanosecond)
			synctest.Wait()

			if got := src.count(); got != load {
				t.Fatalf("loads = %d before the step passed, want %d", got, load)
			}

			time.Sleep(time.Nanosecond)
			synctest.Wait()

			if got := src.count(); got != load+1 {
				t.Fatalf("loads = %d after the step, want %d", got, load+1)
			}
		}
	})
}

// A kick from before Run is covered by its first load.
func TestKickBeforeRun(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r", "v")
		v := newValue(t, src.load)

		v.Kick()

		stop := start(t, v)
		defer stop()

		if got := src.count(); got != 1 {
			t.Errorf("loads = %d, want 1", got)
		}
	})
}
