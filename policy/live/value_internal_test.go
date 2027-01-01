package live

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// queued starts a caller behind a running load, lets then change the Value as
// the loads that ran before the caller woke would have, and returns the number
// of loads the caller started and its error.
func queued(t *testing.T, then func(v *Value[int])) (loads int, err error) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) {
		v, newErr := New(func(context.Context, uint64) (Snapshot[int], error) {
			loads++

			return Snapshot[int]{Sequence: 1}, nil
		})
		if newErr != nil {
			t.Fatalf("New: %v", newErr)
		}

		old := &flight{done: make(chan struct{})}
		v.running = old
		done := make(chan error)

		go func() {
			_, err := v.GetFresh(t.Context(), 0)
			done <- err
		}()

		synctest.Wait()

		v.mu.Lock()
		v.running, v.started = nil, 1
		then(v)
		close(old.done)
		v.mu.Unlock()

		err = <-done
	})

	return loads, err
}

// A caller must not join a load that its waiters have canceled: its error says
// nothing about the source.
func TestAbandonedLoadIsNotJoined(t *testing.T) {
	t.Parallel()

	loads, err := queued(t, func(v *Value[int]) {
		f := &flight{n: 1, done: make(chan struct{}), abandoned: true, err: context.Canceled}
		v.running = f

		go func() {
			synctest.Wait() // the caller is waiting for f

			v.mu.Lock()
			defer v.mu.Unlock()

			v.running = nil
			close(f.done)
		}()
	})
	if err != nil || loads != 1 {
		t.Errorf("GetFresh() error = %v after %d loads, want its own load", err, loads)
	}
}

// Callers queued together share a load that finished before they ran.
func TestFinishedLoadIsShared(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	loads, err := queued(t, func(v *Value[int]) { v.last = result{n: 1, err: boom} })
	if !errors.Is(err, boom) || loads != 0 {
		t.Errorf("GetFresh() error = %v after %d loads, want the finished load's", err, loads)
	}
}

// Get must answer while the lock of the Value is held.
func TestGetTakesNoLock(t *testing.T) {
	t.Parallel()

	v, err := New(func(context.Context, uint64) (Snapshot[int], error) {
		return Snapshot[int]{Value: 42, Sequence: 1}, nil
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := v.GetFresh(t.Context(), 0); err != nil {
		t.Fatalf("GetFresh: %v", err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	// A Get that locked would deadlock here.
	got, err := v.Get()
	if err != nil || got.Value != 42 {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
}
