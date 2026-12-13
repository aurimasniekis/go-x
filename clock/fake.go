package clock

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Fake is a clock that moves only when told to, for tests. [Fake.Advance]
// and [Fake.Set] move it and fire the timers from [Fake.After] that have
// come due, in deadline order; [Fake.Waiters] and [Fake.AwaitWaiters] tell a
// test when the code under test is waiting, so tests need no sleeps.
//
// The zero value is ready to use and starts at the zero time; [NewFake]
// starts at a chosen instant. All times are kept in UTC. A Fake is safe for
// concurrent use and must not be copied after first use.
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
	changed chan struct{} // closed and cleared when waiters changes
}

type waiter struct {
	at time.Time
	ch chan time.Time
}

// NewFake returns a Fake set to t, converted to UTC.
func NewFake(t time.Time) *Fake {
	return &Fake{now: t.UTC()}
}

// Now returns the fake's current time.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.now
}

// After returns a channel that receives the timer's deadline, Now()+d, once
// the fake has been moved to or past it. A d of zero or less fires at once
// with the current time. The channel has a buffer of one, so moving the
// clock never blocks on a reader that has gone away.
func (f *Fake) After(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- f.now

		return ch
	}

	f.waiters = append(f.waiters, waiter{at: f.now.Add(d), ch: ch})
	f.notifyLocked()

	return ch
}

// Advance moves the clock forward by d and fires every timer that has come
// due. A negative d moves it back and fires nothing.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.setLocked(f.now.Add(d))
}

// Set moves the clock to t, converted to UTC, and fires every timer whose
// deadline is at or before t. Moving it back fires nothing; timers keep
// their deadlines.
func (f *Fake) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.setLocked(t.UTC())
}

// Waiters returns the number of timers from [Fake.After] that have not fired.
// Timers whose channel the caller abandoned still count, since the fake
// cannot tell; it only learns of a timer when it fires.
func (f *Fake) Waiters() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.waiters)
}

// AwaitWaiters blocks until at least n timers are pending, so a test can
// advance the clock only once the code under test is waiting on it. It
// returns nil at once if n are already pending, and otherwise an error
// wrapping ctx.Err() when ctx ends first.
func (f *Fake) AwaitWaiters(ctx context.Context, n int) error {
	for {
		f.mu.Lock()
		if len(f.waiters) >= n {
			f.mu.Unlock()

			return nil
		}

		if f.changed == nil {
			f.changed = make(chan struct{})
		}

		changed := f.changed
		f.mu.Unlock()

		select {
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("clock: waiting for %d timers: %w", n, ctx.Err())
		}
	}
}

func (f *Fake) setLocked(t time.Time) {
	f.now = t

	var due []waiter

	kept := f.waiters[:0]
	for _, w := range f.waiters {
		if w.at.After(t) {
			kept = append(kept, w)
		} else {
			due = append(due, w)
		}
	}

	clear(f.waiters[len(kept):])
	f.waiters = kept

	if len(due) == 0 {
		return
	}

	// Stable, so timers with the same deadline fire in creation order.
	slices.SortStableFunc(due, func(a, b waiter) int { return a.at.Compare(b.at) })

	for _, w := range due {
		w.ch <- w.at // buffered and sent once: never blocks
	}

	f.notifyLocked()
}

func (f *Fake) notifyLocked() {
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
}
