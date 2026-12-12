package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrNoStore is returned by the methods of a [Backoff] that has no store,
// such as the zero Backoff. Create one with [NewBackoff].
var ErrNoStore = errors.New("ratelimit: backoff has no store")

// maxFailures caps the failure count a [Backoff] stores, far beyond the
// point where the delay reaches its maximum.
const maxFailures = 1 << 30

// BackoffState is what a [Backoff] remembers about one key.
type BackoffState struct {
	// Failures counts the failures since the key was last reset or
	// forgotten.
	Failures int
	// LastFailure is when the most recent failure was recorded.
	LastFailure time.Time
}

// BackoffStore keeps [BackoffState] values by key, usually in the
// application's database so that throttling survives restarts and is
// shared between instances. [MemoryStore] is an in-process
// implementation; package ratelimittest checks any implementation.
//
// Implementations must be safe for concurrent use. They should keep
// LastFailure to at least millisecond precision and must treat keys as
// opaque byte strings (keys can contain any characters, including none).
type BackoffStore interface {
	// Get returns the state stored for key. A key with no state returns
	// the zero state, false and a nil error.
	Get(ctx context.Context, key string) (BackoffState, bool, error)
	// Put stores s for key, replacing any previous state.
	Put(ctx context.Context, key string, s BackoffState) error
	// Delete removes the state of key. Deleting a key with no state is not
	// an error.
	Delete(ctx context.Context, key string) error
}

// Backoff is a persistent exponential-backoff throttle for credentials:
// passwords, MFA codes, recovery codes. Each key (typically one for the
// account and one for the client's IP, see [IPKey]) is allowed a few free
// failures; after that each failure doubles how long the key is blocked,
// up to a maximum. A key is forgotten once it has had no failure for the
// decay period, or when [Backoff.Reset] is called.
//
// With the defaults ([DefaultFree], [DefaultBaseDelay], [DefaultMaxDelay],
// [DefaultDecay]) the fourth failure blocks the key for 1 s, the fifth for
// 2 s, then 4 s, 8 s and so on until 15 min, and a key is forgotten a day
// after its last failure. [Backoff.Delay] gives the schedule.
//
// A Backoff is safe for concurrent use. Within one process, failures for
// the same key are recorded one at a time, so none are lost. Across
// processes sharing a store, two failures recorded at the same instant can
// count as one unless the store serializes them; see the storage guide.
// The zero Backoff returns [ErrNoStore]; create one with [NewBackoff].
type Backoff struct {
	store     BackoffStore
	clock     func() time.Time
	free      int
	baseDelay time.Duration
	maxDelay  time.Duration
	decay     time.Duration
	locks     Locks
}

// NewBackoff returns a Backoff that keeps its state in store. Options:
// [WithClock], [WithFree], [WithBaseDelay], [WithMaxDelay], [WithDecay].
//
// NewBackoff panics if store is nil or the maximum delay is below the base
// delay.
func NewBackoff(store BackoffStore, opts ...Option) *Backoff {
	if store == nil {
		panic("ratelimit: NewBackoff: nil store")
	}
	c := newConfig(opts)
	if c.maxDelay < c.baseDelay {
		panic(fmt.Sprintf("ratelimit: NewBackoff: max delay %v is below base delay %v", c.maxDelay, c.baseDelay))
	}
	return &Backoff{
		store:     store,
		clock:     c.clock,
		free:      c.free,
		baseDelay: c.baseDelay,
		maxDelay:  c.maxDelay,
		decay:     c.decay,
	}
}

// Delay returns how long a key is blocked after its failures-th failure:
// zero up to the free failures, then the base delay, doubling with each
// further failure up to the maximum delay.
func (b *Backoff) Delay(failures int) time.Duration {
	if failures <= b.free || b.baseDelay <= 0 {
		return 0
	}
	d := b.baseDelay
	for range failures - b.free - 1 {
		if d >= b.maxDelay/2 {
			return b.maxDelay
		}
		d *= 2
	}
	return min(d, b.maxDelay)
}

// Blocked reports whether any of keys is blocked and, if so, how long
// until all of them are free again. Call it before checking a credential
// and refuse the attempt without checking while it reports true. Blocked
// changes nothing.
//
// Blocked returns the first error from the store, wrapped; the result is
// then (true, 0, err), so a caller that ignores the error fails closed.
func (b *Backoff) Blocked(ctx context.Context, keys ...string) (blocked bool, retryAfter time.Duration, err error) {
	if b.store == nil {
		return true, 0, ErrNoStore
	}
	now := b.clock()
	for _, key := range keys {
		st, ok, err := b.store.Get(ctx, key)
		if err != nil {
			return true, 0, fmt.Errorf("ratelimit: backoff: read state: %w", err)
		}
		if !ok || b.forgotten(st, now) {
			continue
		}
		d := b.Delay(st.Failures)
		wait := min(st.LastFailure.Add(d).Sub(now), d)
		if wait > 0 {
			blocked = true
			retryAfter = max(retryAfter, wait)
		}
	}
	return blocked, retryAfter, nil
}

// Fail records one failure for each of keys (a key given twice counts
// once). It does not check whether a key is blocked; call [Backoff.Blocked]
// first.
//
// Fail tries every key even when one fails and returns the store's errors,
// wrapped and joined, or the context's error while waiting for another
// call recording a failure for the same key.
func (b *Backoff) Fail(ctx context.Context, keys ...string) error {
	if b.store == nil {
		return ErrNoStore
	}
	now := b.clock()
	var errs []error
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if err := b.fail(ctx, key, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (b *Backoff) fail(ctx context.Context, key string, now time.Time) error {
	unlock, err := b.locks.Lock(ctx, key)
	if err != nil {
		return fmt.Errorf("ratelimit: backoff: record failure: %w", err)
	}
	defer unlock()
	st, ok, err := b.store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("ratelimit: backoff: read state: %w", err)
	}
	if !ok || b.forgotten(st, now) || st.Failures < 0 {
		st = BackoffState{}
	}
	st.Failures = min(st.Failures+1, maxFailures)
	st.LastFailure = now
	if err := b.store.Put(ctx, key, st); err != nil {
		return fmt.Errorf("ratelimit: backoff: write state: %w", err)
	}
	return nil
}

// Reset forgets the failures of each of keys. Call it after a successful
// attempt for the keys the success proves something about: the account
// key, not the IP key, or an attacker could clear their IP's failures by
// logging in to an account of their own.
//
// Reset tries every key and returns the store's errors, wrapped and joined.
func (b *Backoff) Reset(ctx context.Context, keys ...string) error {
	if b.store == nil {
		return ErrNoStore
	}
	var errs []error
	for _, key := range keys {
		if err := b.store.Delete(ctx, key); err != nil {
			errs = append(errs, fmt.Errorf("ratelimit: backoff: delete state: %w", err))
		}
	}
	return errors.Join(errs...)
}

// forgotten reports whether st has decayed: no failure for the decay
// period, and no longer blocked.
func (b *Backoff) forgotten(st BackoffState, now time.Time) bool {
	return now.Sub(st.LastFailure) >= max(b.decay, b.Delay(st.Failures))
}
