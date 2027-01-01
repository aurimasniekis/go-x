package live_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/clock"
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

// jumping is a clock whose wall time can jump while its timers do not, as the
// system clock's can.
type jumping struct{ offset *atomic.Int64 }

func (j jumping) Now() time.Time { return time.Now().Add(time.Duration(j.offset.Load())) }

func (jumping) After(d time.Duration) <-chan time.Time { return time.After(d) }

// queuedStart makes a caller wait 8s for a load and then start the next one,
// which never answers, and lets the caller run out of time at 10s.
func queuedStart(t *testing.T, jump time.Duration) (v *live.Value[string], cause func() error, release func()) {
	t.Helper()

	var (
		calls  atomic.Int64
		loadOf atomic.Value
		offset atomic.Int64
	)

	block := make(chan struct{})
	v = newValue(t, func(ctx context.Context, _ uint64) (live.Snapshot[string], error) {
		if calls.Add(1) == 1 {
			time.Sleep(8 * time.Second)

			return live.Snapshot[string]{Sequence: 1}, nil
		}

		loadOf.Store(ctx)
		<-block

		return live.Snapshot[string]{}, live.ErrUnchanged
	}, live.WithClock(jumping{offset: &offset}))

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

	synctest.Wait()
	offset.Store(int64(jump))

	if err := <-done; !errors.Is(err, live.ErrLoadTimeout) {
		t.Fatalf("queued GetFresh() error = %v, want ErrLoadTimeout", err)
	}

	synctest.Wait()

	return v, func() error {
		ctx, ok := loadOf.Load().(context.Context)
		if !ok {
			t.Fatal("the second load did not start")
		}

		return context.Cause(ctx)
	}, func() { close(block) }
}

// A queued caller that gives up does not expire the load it started late, even
// if the clock has jumped forward.
func TestQueuedCallerAfterClockJump(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		v, cause, release := queuedStart(t, time.Hour)
		defer release()

		if s := v.Status(); s.Failures != 0 || cause() != nil {
			t.Errorf("Status() = %+v, load canceled with %v; want neither", s, cause())
		}
	})
}

// A hung load that nobody waits for any more is canceled and recorded at its
// own timeout.
func TestHungLoadWithoutWaiters(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		v, cause, release := queuedStart(t, 0)
		defer release()

		time.Sleep(live.DefaultLoadTimeout)
		synctest.Wait()

		if s := v.Status(); !errors.Is(s.LastError, live.ErrLoadTimeout) || s.Failures != 1 ||
			!errors.Is(cause(), live.ErrLoadTimeout) {
			t.Errorf("Status() = %+v, cause %v; want ErrLoadTimeout", s, cause())
		}
	})
}

// A load that finishes after its timeout does not end staleness; the next one
// in time does.
func TestLateAnswerKeepsStaleness(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		v, src, fake := fakeValueWithHang(t)
		release := src.hang()
		done := make(chan error)

		go func() {
			_, err := v.GetFresh(t.Context(), 0)
			done <- err
		}()

		synctest.Wait()
		fake.Advance(2 * time.Hour)

		if err := <-done; !errors.Is(err, live.ErrLoadTimeout) {
			t.Fatalf("GetFresh() error = %v, want ErrLoadTimeout", err)
		}

		synctest.Wait()

		if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
			t.Fatalf("Get() error = %v, want ErrStale", err)
		}

		fake.Set(epoch.Add(20 * time.Second))
		release()
		synctest.Wait()

		if s := v.Status(); s.LastError != nil || s.Fresh {
			t.Errorf("Status() = %+v, want the late answer applied and stale", s)
		}

		if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
			t.Fatalf("Get() after a late answer: error = %v, want ErrStale", err)
		}

		confirm(t, v)
		wantValue(t, v, "one")
	})
}

// hanging is a source that can be made to answer late with ErrUnchanged.
type hanging struct {
	block atomic.Pointer[chan struct{}]
}

// hang makes the next load wait until release is called.
func (h *hanging) hang() (release func()) {
	ch := make(chan struct{})
	h.block.Store(&ch)

	return func() { close(ch) }
}

func (h *hanging) load(_ context.Context, have uint64) (live.Snapshot[string], error) {
	if ch := h.block.Swap(nil); ch != nil {
		<-*ch
	}

	if have == 1 {
		return live.Snapshot[string]{}, live.ErrUnchanged
	}

	return live.Snapshot[string]{Value: "one", Sequence: 1}, nil
}

func fakeValueWithHang(t *testing.T) (*live.Value[string], *hanging, *clock.Fake) {
	t.Helper()

	src := &hanging{}
	fake := clock.NewFake(epoch)
	v := newValue(t, src.load, live.WithClock(fake))
	confirm(t, v)

	return v, src, fake
}

// Finding the value stale makes Run confirm it at once.
func TestStaleKicksRun(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		v, src, fake := fakeValue(t)
		stop := start(t, v)
		defer stop()

		loads := src.count()
		fake.Set(epoch.Add(-time.Second))

		if _, err := v.Get(); !errors.Is(err, live.ErrStale) {
			t.Fatalf("Get() error = %v, want ErrStale", err)
		}

		synctest.Wait()
		wantValue(t, v, "one")

		if got := src.count(); got != loads+1 {
			t.Errorf("loads = %d, want %d", got, loads+1)
		}
	})
}

// A callback stopped by an earlier one is not called for the same swap.
func TestOnChangeStopDuringDelivery(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r", "v")
		v := newValue(t, src.load)

		var stopB func()

		ran := 0

		v.OnChange(func(live.Snapshot[string]) { stopB() })
		stopB = v.OnChange(func(live.Snapshot[string]) { ran++ })

		confirm(t, v)
		synctest.Wait()

		if ran != 0 {
			t.Errorf("the stopped callback ran %d times", ran)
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
