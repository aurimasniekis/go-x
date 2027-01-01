package live

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Snapshot is one immutable version of a value. Sequence orders versions: a
// [Value] never replaces a snapshot with one of an equal or lower Sequence.
type Snapshot[T any] struct {
	// Value is shared by every reader. Neither the loader nor a reader may
	// change it, or anything it points to, once the loader has returned it.
	Value T
	// Revision names the content, such as a digest. It may be empty.
	Revision string
	// Sequence starts at 1 and grows with every new version, including a
	// return to older content.
	Sequence uint64
}

// Loader returns the current snapshot, or [ErrUnchanged] if Sequence is still
// have. have is 0 until the first snapshot, and the loader must then return
// one.
//
// [ErrUnchanged] is only right when the source's sequence equals have: a
// loader that also returns it for a lower one hides a source that went back.
//
// A Loader does whatever makes a value usable, such as fetching, parsing and
// validating it, and returns an error if any step fails. It must return when
// ctx is done, and must not call [Value.GetFresh] on the Value it loads for.
// A [Value] never calls it concurrently.
type Loader[T any] func(ctx context.Context, have uint64) (Snapshot[T], error)

// Status describes how current a [Value] is, for health checks, metrics and
// reports of convergence.
type Status struct {
	// Revision and Sequence are those of the current snapshot. Sequence is
	// 0 before the first successful load.
	Revision string
	Sequence uint64
	// ConfirmedAt is the start of the last load that confirmed the current
	// snapshot, or the zero time before the first.
	ConfirmedAt time.Time
	// Fresh reports whether [Value.Get] would serve the snapshot now.
	Fresh bool
	// LastError is why the last load failed, or nil if it succeeded or none
	// has finished.
	LastError error
	// Failures counts the loads that failed since the last one that did not.
	Failures int
}

// Value holds the current version of a loaded value. Build one with [New]; the
// zero Value is never loaded. A Value is safe for concurrent use and must not
// be copied after first use.
type Value[T any] struct {
	loader Loader[T]
	cfg    config
	kick   chan struct{}

	// state is nil until the first successful load. Readers load it without
	// a lock; it is replaced, never changed, and only while mu is held.
	state atomic.Pointer[state[T]]

	mu        sync.Mutex
	running   *flight // the load in progress, or nil
	started   uint64  // loads started so far
	lastErr   error
	failures  int
	subs      []*subscriber[T]
	notifying bool
}

type state[T any] struct {
	snap Snapshot[T]
	at   time.Time // start of the load that last confirmed snap
}

// flight is one call of the loader. Its fields other than n and done are
// guarded by Value.mu; err is also safe to read once done is closed.
type flight struct {
	n         uint64
	done      chan struct{}
	cancel    context.CancelCauseFunc
	err       error
	waiters   int
	abandoned bool // every waiter left, and cancel was called
}

type subscriber[T any] struct {
	fn   func(Snapshot[T])
	sent uint64
}

// New returns a Value that gets its snapshots from loader. It does not call
// loader: nothing is loaded until [Value.Run] or [Value.GetFresh] does. It
// returns an error wrapping [ErrInvalidOption] for a nil loader or a bad
// option.
func New[T any](loader Loader[T], opts ...Option) (*Value[T], error) {
	if loader == nil {
		return nil, fmt.Errorf("%w: nil loader", ErrInvalidOption)
	}

	cfg, err := newConfig(opts)
	if err != nil {
		return nil, err
	}

	return &Value[T]{loader: loader, cfg: cfg, kick: make(chan struct{}, 1)}, nil
}

// Get returns the current snapshot if it was confirmed within the maximum
// age. Otherwise it returns the zero Snapshot and [ErrNotLoaded] or
// [ErrStale]. It does not block, takes no lock and never calls the loader.
func (v *Value[T]) Get() (Snapshot[T], error) {
	s := v.state.Load()
	if s == nil {
		return Snapshot[T]{}, ErrNotLoaded
	}

	if !v.within(s.at, v.cfg.maxAge) {
		return Snapshot[T]{}, ErrStale
	}

	return s.snap, nil
}

// GetFresh is [Value.Get] for an operation that needs a stricter age. It
// returns the current snapshot at once if it was confirmed within maxAge, and
// otherwise loads and waits for the result. A maxAge of 0 always loads. A
// maxAge above the configured maximum age counts as the configured one.
//
// The load it waits for starts after the call, so it sees every change made
// at the source before the call; callers that arrive together share one load.
// The wait ends with ctx or after the load timeout ([WithLoadTimeout]).
//
// When no load confirms the snapshot, it returns the zero Snapshot and an
// error wrapping [ErrStale], or [ErrNotLoaded] if there is none, and the
// cause: the loader's error, [ErrSequenceRegressed], [ErrRevisionConflict],
// [ErrInvalidSnapshot], [ErrLoaderPanic], [ErrLoadTimeout] or the error of
// ctx. A negative maxAge returns an error wrapping [ErrInvalidOption].
func (v *Value[T]) GetFresh(ctx context.Context, maxAge time.Duration) (Snapshot[T], error) {
	if maxAge < 0 {
		return Snapshot[T]{}, fmt.Errorf("%w: negative age %v", ErrInvalidOption, maxAge)
	}

	if v.loader == nil {
		return Snapshot[T]{}, ErrNotLoaded
	}

	maxAge = min(maxAge, v.cfg.maxAge)
	if s := v.state.Load(); s != nil && maxAge > 0 && v.within(s.at, maxAge) {
		return s.snap, nil
	}

	if err := v.load(ctx); err != nil {
		sentinel := ErrStale
		if v.state.Load() == nil {
			sentinel = ErrNotLoaded
		}

		return Snapshot[T]{}, fmt.Errorf("%w: %w", sentinel, err)
	}

	return v.Get()
}

// Run keeps the value fresh until ctx is done, and then returns an error
// wrapping ctx.Err(). It loads at once, then again after the interval
// ([WithInterval]), after a failure as the backoff says ([WithBackoff]), and
// as soon as it can after [Value.Kick]. Load errors do not stop it; see
// [Value.Status]. Call it from one goroutine. On a zero Value it returns an
// error wrapping [ErrInvalidOption].
func (v *Value[T]) Run(ctx context.Context) error {
	if v.loader == nil {
		return fmt.Errorf("%w: zero Value has no loader", ErrInvalidOption)
	}

	refresh := v.cfg.refresh()

	for {
		// The load below covers every kick received so far.
		select {
		case <-v.kick:
		default:
		}

		var delay time.Duration
		if err := v.load(ctx); err != nil {
			delay = v.cfg.retry.Delay(v.Status().Failures, v.cfg.rnd)
		} else {
			delay = refresh.Delay(1, v.cfg.rnd)
		}

		if ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-v.kick:
			case <-v.cfg.clock.After(delay):
			}
		}

		if err := ctx.Err(); err != nil {
			return fmt.Errorf("live: run: %w", err)
		}
	}
}

// Kick tells [Value.Run] that the source has probably changed. It does not
// block; kicks that arrive before Run acts on them merge into one. A kick is
// only a hint: a lost one costs at most one interval.
func (v *Value[T]) Kick() {
	select {
	case v.kick <- struct{}{}:
	default:
	}
}

// OnChange registers fn to be called with the new snapshot after a swap, and
// with the current one if there already is one. [Value.Get] already returns
// the new snapshot when fn runs.
//
// Calls happen on a goroutine of the Value, one at a time, with growing
// sequences. Versions that are replaced while a callback is still running are
// skipped: fn is then called with the latest. A slow fn delays the other
// callbacks but no load. A panic in fn is not recovered. A nil fn is ignored.
func (v *Value[T]) OnChange(fn func(Snapshot[T])) {
	if fn == nil {
		return
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	v.subs = append(v.subs, &subscriber[T]{fn: fn})
	v.notifyLocked()
}

// Status reports the current snapshot and the outcome of the last load.
func (v *Value[T]) Status() Status {
	v.mu.Lock()
	defer v.mu.Unlock()

	status := Status{LastError: v.lastErr, Failures: v.failures}
	if s := v.state.Load(); s != nil {
		status.Revision = s.snap.Revision
		status.Sequence = s.snap.Sequence
		status.ConfirmedAt = s.at
		status.Fresh = v.within(s.at, v.cfg.maxAge)
	}

	return status
}

// within reports whether a confirmation at the time at is at most maxAge old.
// A negative age means the clock went backwards, and is too old.
func (v *Value[T]) within(at time.Time, maxAge time.Duration) bool {
	age := v.cfg.clock.Now().Sub(at)

	return age >= 0 && age <= maxAge
}

// load waits for the result of a load that starts after this call, starting
// one if none is running.
func (v *Value[T]) load(ctx context.Context) error {
	timeout := v.cfg.clock.After(v.cfg.loadTimeout)

	v.mu.Lock()
	arrival := v.started

	for {
		if err := ctx.Err(); err != nil {
			v.mu.Unlock()

			return fmt.Errorf("live: load: %w", err)
		}

		f := v.running
		if f == nil {
			f = v.startLocked(ctx)
		}

		// A load that was already running may have read the source before
		// this call: wait it out and take the next one.
		join := f.n > arrival && !f.abandoned
		if join {
			f.waiters++
		}
		v.mu.Unlock()

		select {
		case <-f.done:
			if join {
				return f.err
			}
		case <-ctx.Done():
			if join {
				v.leave(f, nil)
			}

			return fmt.Errorf("live: load: %w", ctx.Err())
		case <-timeout:
			if join {
				v.leave(f, ErrLoadTimeout)
			}

			return ErrLoadTimeout
		}

		v.mu.Lock()
	}
}

// startLocked starts a load. The loader gets the values of ctx but not its
// cancellation, because other callers may come to depend on the load.
func (v *Value[T]) startLocked(ctx context.Context) *flight {
	loadCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))

	v.started++
	f := &flight{n: v.started, done: make(chan struct{}), cancel: cancel}
	v.running = f

	var have uint64
	if s := v.state.Load(); s != nil {
		have = s.snap.Sequence
	}

	go v.call(loadCtx, f, have, v.cfg.clock.Now())

	return f
}

// leave removes a waiter from f and cancels f if it was the last one.
// timeout is ErrLoadTimeout if the waiter ran out of time, else nil.
func (v *Value[T]) leave(f *flight, timeout error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	f.waiters--
	if f.waiters > 0 || v.running != f {
		return
	}

	f.abandoned = true
	f.cancel(timeout)

	if timeout != nil {
		v.lastErr = timeout
		v.failures++
	}
}

// call runs the loader for f and applies what it returns.
func (v *Value[T]) call(ctx context.Context, f *flight, have uint64, start time.Time) {
	var snap Snapshot[T]

	// Kept if the loader does not return at all, as with runtime.Goexit.
	err := ErrLoaderPanic

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrLoaderPanic, r)
		}

		v.finish(f, start, snap, err)
	}()

	snap, err = v.loader(ctx, have)
}

func (v *Value[T]) finish(f *flight, start time.Time, snap Snapshot[T], err error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	f.err = v.applyLocked(start, snap, err)

	switch {
	case f.err == nil:
		v.lastErr, v.failures = nil, 0
		v.notifyLocked()
	case !f.abandoned:
		// The failure of an abandoned load says nothing new: a timeout is
		// already recorded, and a canceled caller is not a failing source.
		v.lastErr = f.err
		v.failures++
	}

	v.running = nil
	f.cancel(nil)
	close(f.done)
}

// applyLocked swaps in or confirms a snapshot, or says why it did neither.
func (v *Value[T]) applyLocked(start time.Time, snap Snapshot[T], err error) error {
	old := v.state.Load()

	switch {
	case errors.Is(err, ErrUnchanged):
		if old == nil {
			return fmt.Errorf("%w: unchanged before any snapshot", ErrInvalidSnapshot)
		}

		snap = old.snap
	case err != nil:
		return fmt.Errorf("live: load: %w", err)
	case snap.Sequence == 0:
		return fmt.Errorf("%w: sequence 0", ErrInvalidSnapshot)
	case old == nil || snap.Sequence > old.snap.Sequence:
	case snap.Sequence < old.snap.Sequence:
		return fmt.Errorf("%w: got %d, have %d", ErrSequenceRegressed, snap.Sequence, old.snap.Sequence)
	case snap.Revision != old.snap.Revision:
		return fmt.Errorf("%w: sequence %d", ErrRevisionConflict, snap.Sequence)
	default:
		snap = old.snap // a duplicate: keep the value readers already have
	}

	v.state.Store(&state[T]{snap: snap, at: start})

	return nil
}

// notifyLocked starts delivering the current snapshot to the subscribers that
// have not had it, unless that is already happening.
func (v *Value[T]) notifyLocked() {
	if v.notifying || len(v.subs) == 0 || v.state.Load() == nil {
		return
	}

	v.notifying = true

	go v.notify()
}

// notify calls the subscribers in turn until all have the latest snapshot.
func (v *Value[T]) notify() {
	// No deferred unlock: fn runs unlocked and may panic.
	v.mu.Lock()

	for again := true; again; {
		again = false

		// A subscriber is only added while a callback runs, unlocked, so
		// the pass that follows one with a call reaches it.
		for i := range len(v.subs) {
			sub, s := v.subs[i], v.state.Load()
			if sub.sent >= s.snap.Sequence {
				continue
			}

			sub.sent, again = s.snap.Sequence, true

			v.mu.Unlock()
			sub.fn(s.snap)
			v.mu.Lock()
		}
	}

	v.notifying = false
	v.mu.Unlock()
}
