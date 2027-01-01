package live_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/policy/live"
)

// A loader that ignores its context does not hold up GetFresh beyond the load
// timeout, is not called again until it returns, and its late answer still
// applies.
func TestLoadTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		calls := 0

		var cause error

		v := newValue(t, func(ctx context.Context, _ uint64) (live.Snapshot[string], error) {
			calls++

			<-release

			cause = context.Cause(ctx)

			return live.Snapshot[string]{Value: "late", Sequence: 1}, nil
		})

		for range 2 {
			began := time.Now()

			_, err := v.GetFresh(t.Context(), 0)
			if !errors.Is(err, live.ErrNotLoaded) || !errors.Is(err, live.ErrLoadTimeout) {
				t.Fatalf("GetFresh() error = %v, want ErrNotLoaded and ErrLoadTimeout", err)
			}

			if d := time.Since(began); d != live.DefaultLoadTimeout {
				t.Errorf("GetFresh() took %v, want %v", d, live.DefaultLoadTimeout)
			}
		}

		synctest.Wait() // orders the loader's write of calls before the read

		if s := v.Status(); !errors.Is(s.LastError, live.ErrLoadTimeout) || s.Failures != 1 || calls != 1 {
			t.Errorf("Status() = %+v, loads = %d; want one timeout", s, calls)
		}

		close(release)
		synctest.Wait()

		if !errors.Is(cause, live.ErrLoadTimeout) {
			t.Errorf("cause of the load context = %v, want ErrLoadTimeout", cause)
		}

		// The snapshot is 20s old, counted from the start of the load.
		wantValue(t, v, "late")

		if s := v.Status(); s.LastError != nil || s.Failures != 0 {
			t.Errorf("Status() = %+v, want no error", s)
		}
	})
}

// A canceled caller stops the load only if nobody else waits for it, and is
// not counted as a failure of the source.
func TestCanceledCallers(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// The context of the latest load.
		var loads []context.Context

		release := make(chan struct{}, 1)
		v := newValue(t, func(ctx context.Context, _ uint64) (live.Snapshot[string], error) {
			loads = append(loads, ctx)

			select {
			case <-release:
				return live.Snapshot[string]{Value: "one", Sequence: 1}, nil
			case <-ctx.Done():
				return live.Snapshot[string]{}, ctx.Err()
			}
		})

		get := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)

			go func() {
				_, err := v.GetFresh(ctx, 0)
				done <- err
			}()

			synctest.Wait()

			return done
		}

		// The only waiter leaves: the load is canceled.
		ctx, cancel := context.WithCancel(t.Context())
		alone := get(ctx)

		cancel()

		if err := <-alone; !errors.Is(err, context.Canceled) {
			t.Errorf("GetFresh() error = %v, want context.Canceled", err)
		}

		synctest.Wait()

		if loads[len(loads)-1].Err() == nil {
			t.Error("the load was not canceled")
		}

		if s := v.Status(); s.LastError != nil || s.Failures != 0 {
			t.Errorf("Status() = %+v, want no failure", s)
		}

		// Two callers queued behind a load share the next one; one leaving
		// does not cancel it.
		first := get(t.Context())
		ctx, cancel = context.WithCancel(t.Context())
		leaver := get(ctx)
		stayer := get(t.Context())
		queuedCtx, cancelQueued := context.WithCancel(t.Context())
		queued := get(queuedCtx)

		cancelQueued()

		if err := <-queued; !errors.Is(err, context.Canceled) {
			t.Errorf("queued GetFresh() error = %v, want context.Canceled", err)
		}

		release <- struct{}{}

		if err := <-first; err != nil {
			t.Errorf("first GetFresh() error = %v", err)
		}

		synctest.Wait()
		cancel()

		if err := <-leaver; !errors.Is(err, context.Canceled) {
			t.Errorf("GetFresh() error = %v, want context.Canceled", err)
		}

		synctest.Wait()

		if loads[len(loads)-1].Err() != nil {
			t.Error("the shared load was canceled")
		}

		release <- struct{}{}

		if err := <-stayer; err != nil {
			t.Errorf("GetFresh() error = %v", err)
		}
	})
}

// A caller behind a load that does not end gives up after the load timeout.
func TestTimeoutWhileQueued(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		v := newValue(t, func(context.Context, uint64) (live.Snapshot[string], error) {
			<-release

			return live.Snapshot[string]{Sequence: 1}, nil
		}, live.WithLoadTimeout(time.Second))

		done := make(chan error, 2)
		get := func() {
			_, err := v.GetFresh(t.Context(), 0)
			done <- err
		}

		go get()
		synctest.Wait()

		go get()

		for range 2 {
			if err := <-done; !errors.Is(err, live.ErrLoadTimeout) {
				t.Errorf("GetFresh() error = %v, want ErrLoadTimeout", err)
			}
		}

		close(release)
	})
}

// A new version is served as soon as it is loaded, however long the maximum
// age; and OnChange reports each swap in order, skipping those a slow
// callback missed.
func TestOnChange(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(1, "r1", "one")

		v := newValue(t, src.load, live.WithMaxAge(24*time.Hour))
		block := make(chan struct{})

		var early, slow []uint64

		v.OnChange(nil)
		v.OnChange(func(s live.Snapshot[string]) {
			early = append(early, s.Sequence)

			if got, err := v.Get(); err != nil || got.Sequence < s.Sequence {
				t.Errorf("Get() in OnChange = %+v, %v", got, err)
			}

			// A callback may ask for a confirmation.
			if _, err := v.GetFresh(t.Context(), 0); err != nil {
				t.Errorf("GetFresh() in OnChange: %v", err)
			}
		})

		confirm(t, v)
		synctest.Wait()

		// Registered after the first load: called with the current one.
		v.OnChange(func(s live.Snapshot[string]) {
			slow = append(slow, s.Sequence)

			if s.Sequence == 1 {
				<-block
			}
		})
		synctest.Wait()

		for seq := uint64(2); seq <= 4; seq++ {
			src.set(seq, "r", "next")
			confirm(t, v)
			synctest.Wait()
			wantValue(t, v, "next")
		}

		confirm(t, v) // unchanged: no call
		close(block)
		synctest.Wait()

		src.set(5, "r5", "five")
		confirm(t, v)
		synctest.Wait()

		// The blocked callback holds up the others, not the loads.
		if want := []uint64{1, 4, 5}; !slices.Equal(early, want) {
			t.Errorf("early callback got %v, want %v", early, want)
		}

		if want := []uint64{1, 4, 5}; !slices.Equal(slow, want) {
			t.Errorf("slow callback got %v, want %v", slow, want)
		}
	})
}
