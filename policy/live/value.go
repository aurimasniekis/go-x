package live

import (
	"context"
	"fmt"
	"slices"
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
// ErrUnchanged must be returned as it is. Wrapped or joined with another
// error, it is a failed load and confirms nothing.
//
// A Loader does whatever makes a value usable, such as fetching, parsing and
// validating it, and returns an error if any step fails. It must return when
// ctx is done, and must not call [Value.GetFresh] on the Value it loads for.
// A [Value] never calls it concurrently.
//
// A load is shared by everyone who waits for it, so what a Loader returns may
// depend only on the source, never on who asked: ctx carries no values of any
// caller. It is canceled after the load timeout ([WithLoadTimeout]), with
// [ErrLoadTimeout] as its cause, or when every caller waiting for the load has
// canceled.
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
	last      result  // the last finished load whose result others may use
	lastErr   error
	failures  int
	subs      []*subscriber[T]
	notifying bool
}

type state[T any] struct {
	snap Snapshot[T]
	at   time.Time // start of the load that last confirmed snap
	// stale is set once the snapshot was found too old. Only a new
	// confirmation, which is a new state, serves it again.
	stale atomic.Bool
}

// result is the outcome of the load numbered n.
type result struct {
	n   uint64
	err error
}

// flight is one call of the loader. Its fields other than n and done are
// guarded by Value.mu; err is also safe to read once done is closed.
type flight struct {
	n         uint64
	done      chan struct{}
	cancel    context.CancelCauseFunc
	err       error
	waiters   int
	abandoned bool // every waiter canceled, and cancel was called
	expired   bool // the load timeout passed, and the failure is recorded
}

type subscriber[T any] struct {
	fn      func(Snapshot[T])
	sent    uint64
	stopped bool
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
//
// Once Get, [Value.Status] or a failed load has found the snapshot older than
// the maximum age, or from the future, it stays stale until a load confirms
// it, even if the clock is set back into range. A load that finishes after its
// timeout does not count for this: it applies its answer but leaves the
// snapshot stale, until a load that finishes in time. The first to find a
// snapshot stale also kicks [Value.Run].
func (v *Value[T]) Get() (Snapshot[T], error) {
	s := v.state.Load()
	if s == nil {
		return Snapshot[T]{}, ErrNotLoaded
	}

	if !v.serves(s) {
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
// After a slow load the confirmation can be older than maxAge, but it still
// includes every change made before the call. The wait ends with ctx or after
// the load timeout ([WithLoadTimeout]).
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
	if s := v.state.Load(); s != nil && maxAge > 0 && !s.stale.Load() && v.within(s.at, maxAge) {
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
// sooner after [Value.Kick]. Load errors do not stop it; see [Value.Status].
// It can return while a canceled call of the loader is still ending. Call it
// from one goroutine. On a zero Value it returns an error wrapping
// [ErrInvalidOption].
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

		// floor is the part of the delay that a kick does not cut short.
		var floor, delay time.Duration

		if err := v.load(ctx); err != nil {
			floor = v.cfg.retry.Delay(1, v.cfg.rnd)
			delay = floor

			if n := v.Status().Failures; n > 1 {
				delay = max(floor, v.cfg.retry.Delay(n, v.cfg.rnd))
			}
		} else {
			delay = refresh.Delay(1, v.cfg.rnd)
		}

		v.pause(ctx, floor, delay)

		if err := ctx.Err(); err != nil {
			return fmt.Errorf("live: run: %w", err)
		}
	}
}

// pause waits for delay, or until ctx is done. A kick ends the wait early,
// but not before floor has passed.
func (v *Value[T]) pause(ctx context.Context, floor, delay time.Duration) {
	if floor > 0 {
		select {
		case <-ctx.Done():
			return
		case <-v.cfg.clock.After(floor):
		}
	}

	if delay <= floor || ctx.Err() != nil {
		return
	}

	select {
	case <-ctx.Done():
	case <-v.kick:
	case <-v.cfg.clock.After(delay - floor):
	}
}

// Kick tells [Value.Run] that the source has probably changed. It does not
// block; kicks that arrive before Run acts on them merge into one. A hint
// only wakes Run: it carries no data and confirms nothing. After a failed load
// Run still waits the first backoff step, kicked or not. A lost kick costs at
// most one interval.
func (v *Value[T]) Kick() {
	select {
	case v.kick <- struct{}{}:
	default:
	}
}

// OnChange registers fn to be called with the new snapshot after a swap, and
// with the current one if there already is one. [Value.Get] already returns
// the new snapshot when fn runs, unless it has become stale.
//
// Calls are made one at a time, not on the caller's goroutine, with growing
// sequences. Versions that are replaced while a callback is still running are
// skipped: fn is then called with the latest. A slow fn delays the other
// callbacks but no load. A panic in fn is not recovered; runtime.Goexit ends
// only that call. A nil fn is ignored.
//
// stop removes fn. A call already being delivered when stop returns may still
// start and run to its end. stop may be called more than once, and from fn.
func (v *Value[T]) OnChange(fn func(Snapshot[T])) (stop func()) {
	if fn == nil {
		return func() {}
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	sub := &subscriber[T]{fn: fn}
	v.subs = append(v.subs, sub)
	v.notifyLocked()

	return func() {
		v.mu.Lock()
		defer v.mu.Unlock()

		sub.stopped = true
		// A copy: notify may be ranging over the old slice.
		v.subs = slices.DeleteFunc(slices.Clone(v.subs), func(s *subscriber[T]) bool { return s == sub })
	}
}

// MaxAge returns the maximum age of the value: that of [WithMaxAge], or
// [DefaultMaxAge] without it. [Value.Get] never serves a snapshot that is
// older than this, counted from the start of the load that last confirmed it,
// and may stop earlier, for one when the clock goes backwards. A zero Value
// returns 0. The result never changes and takes no lock.
func (v *Value[T]) MaxAge() time.Duration {
	return v.cfg.maxAge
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
		status.Fresh = v.serves(s)
	}

	return status
}

// within reports whether a confirmation at the time at is at most maxAge old.
// A negative age means the clock went backwards, and is too old.
func (v *Value[T]) within(at time.Time, maxAge time.Duration) bool {
	age := v.cfg.clock.Now().Sub(at)

	return age >= 0 && age <= maxAge
}

// serves reports whether s may be served at the configured maximum age, and
// marks it stale for good if not.
func (v *Value[T]) serves(s *state[T]) bool {
	if s.stale.Load() {
		return false
	}

	if !v.within(s.at, v.cfg.maxAge) {
		if s.stale.CompareAndSwap(false, true) {
			v.Kick() // confirm now rather than at the next interval
		}

		return false
	}

	return true
}

// load waits for the result of a load that starts after this call, starting
// one if none is running or has finished.
func (v *Value[T]) load(ctx context.Context) error {
	timeout := v.cfg.clock.After(v.cfg.loadTimeout)

	v.mu.Lock()
	arrival := v.started
	// own is the load this caller started without waiting first, so that
	// its time and the load's run together.
	var own *flight

	for waited := false; ; waited = true {
		if err := ctx.Err(); err != nil {
			v.mu.Unlock()

			return fmt.Errorf("live: load: %w", err)
		}

		// Another caller's load may have done the work while this one was
		// still waiting to run.
		if last := v.last; last.n > arrival {
			v.mu.Unlock()

			return last.err
		}

		f := v.running
		if f == nil {
			f = v.startLocked() //nolint:contextcheck // a shared load gets no caller's context
			if !waited {
				own = f
			}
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
				v.leave(f)
			}

			return fmt.Errorf("live: load: %w", ctx.Err())
		case <-timeout:
			v.giveUp(f, join, f == own)

			return ErrLoadTimeout
		}

		v.mu.Lock()
	}
}

// startLocked starts a load. Its context is nobody's: callers that share it
// must not lend it their values or their cancellation.
func (v *Value[T]) startLocked() *flight {
	ctx, cancel := context.WithCancelCause(context.Background())
	start := v.cfg.clock.Now()

	v.started++
	f := &flight{n: v.started, done: make(chan struct{}), cancel: cancel}
	v.running = f

	var have uint64
	if s := v.state.Load(); s != nil {
		have = s.snap.Sequence
	}

	go v.watch(f, v.cfg.clock.After(v.cfg.loadTimeout))
	go v.call(ctx, f, have, start)

	return f
}

// watch expires f if it has not finished when the load timeout passes.
func (v *Value[T]) watch(f *flight, timeout <-chan time.Time) {
	select {
	case <-f.done:
	case <-timeout:
		v.mu.Lock()
		defer v.mu.Unlock()

		v.expireLocked(f)
	}
}

// expireLocked cancels a load that is past its timeout and records the
// failure, once.
func (v *Value[T]) expireLocked(f *flight) {
	if v.running != f || f.expired {
		return
	}

	f.expired = true
	f.cancel(ErrLoadTimeout)
	v.failLocked(ErrLoadTimeout)
}

// failLocked records a failed load.
func (v *Value[T]) failLocked(err error) {
	v.lastErr = err
	v.failures++

	if s := v.state.Load(); s != nil {
		v.serves(s) // marks a snapshot that is already too old
	}
}

// leave removes a canceled waiter from f, and cancels f if it was the last.
func (v *Value[T]) leave(f *flight) {
	v.mu.Lock()
	defer v.mu.Unlock()

	f.waiters--
	if f.waiters == 0 && v.running == f {
		f.abandoned = true
		f.cancel(context.Canceled)
	}
}

// giveUp removes a waiter that ran out of time. It does not cancel f, which
// has its own timeout and may have started long after the waiter. Only when
// own, the two timeouts being one, does it expire f.
func (v *Value[T]) giveUp(f *flight, joined, own bool) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if joined {
		f.waiters--
	}

	// Both timers can be due at once: do not return before it is recorded.
	if own {
		v.expireLocked(f)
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

	f.err = v.applyLocked(start, f.expired, snap, err)
	if f.err != nil && f.expired {
		f.err = fmt.Errorf("%w: %w", ErrLoadTimeout, f.err)
	}

	switch {
	case f.err == nil:
		v.lastErr, v.failures = nil, 0
		v.notifyLocked()
	case !f.abandoned && !f.expired:
		// An expired load is already recorded, and a canceled caller is not
		// a failing source.
		v.failLocked(f.err)
	}

	if f.err == nil || !f.abandoned {
		v.last = result{n: f.n, err: f.err}
	}

	v.running = nil
	f.cancel(nil)
	close(f.done)
}

// applyLocked swaps in or confirms a snapshot, or says why it did neither. A
// late answer, from a load past its timeout, does not end staleness.
func (v *Value[T]) applyLocked(start time.Time, late bool, snap Snapshot[T], err error) error {
	old := v.state.Load()

	switch {
	case err == ErrUnchanged: //nolint:errorlint,err113 // a wrapped or joined one may carry a failure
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

	next := &state[T]{snap: snap, at: start}
	next.stale.Store(late && old != nil && old.stale.Load())
	v.state.Store(next)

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
	// No deferred unlock: a callback runs unlocked and may panic.
	v.mu.Lock()

	for again := true; again; {
		again = false

		// A subscriber is only added while a callback runs, unlocked, so
		// the pass that follows one with a call reaches it.
		for _, sub := range v.subs {
			cur := v.state.Load()
			if sub.stopped || sub.sent >= cur.snap.Sequence {
				continue
			}

			sub.sent, again = cur.snap.Sequence, true

			v.mu.Unlock()
			deliver(sub.fn, cur.snap)
			v.mu.Lock()
		}
	}

	v.notifying = false
	v.mu.Unlock()
}

// deliver calls fn on a goroutine of its own, so that a runtime.Goexit in fn
// ends that call and not the delivery to the others.
func deliver[T any](fn func(Snapshot[T]), snap Snapshot[T]) {
	done := make(chan struct{})

	go func() {
		defer close(done)

		fn(snap)
	}()

	<-done
}
