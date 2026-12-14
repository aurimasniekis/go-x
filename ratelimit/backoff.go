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

// ErrNoKeys is returned by [Backoff.Attempt] when it is given no keys. With
// nothing to throttle, the attempt is refused and nothing is recorded, so a
// caller that builds its key list dynamically fails closed rather than
// letting every credential check through.
var ErrNoKeys = errors.New("ratelimit: backoff has no keys")

// maxCount caps the failure and pending counts a [Backoff] reads from a
// store, far beyond the point where the delay reaches its maximum, so that
// adding them cannot overflow.
const maxCount = 1 << 30

// Backoff is a persistent exponential-backoff throttle for credentials:
// passwords, MFA codes, recovery codes. Each key (typically one for the
// account and one for the client's network, see [IPKey]) is allowed a few
// free failures; after that each failure doubles how long the key is
// blocked, up to a maximum. A key is forgotten once it has had no failure
// and no attempt for the decay period (or the maximum delay, if that is
// longer), or when [Backoff.Reset] is called.
//
// With the defaults ([DefaultFree], [DefaultBaseDelay], [DefaultMaxDelay],
// [DefaultDecay]) the fourth failure blocks the key for 1 s, the fifth for
// 2 s, then 4 s, 8 s and so on until 15 min, and a key is forgotten a day
// after its last failure. [Backoff.Delay] gives the schedule.
//
// Use [Backoff.Attempt] around each credential check: it records the
// attempt in the store before the check, so that parallel guesses, in one
// process or many, cannot all pass before the first failure is recorded.
// [Backoff.Blocked] and [Backoff.Fail] are the read-only check and the
// plain failure count, for flows that do not check a credential
// themselves.
//
// A Backoff is safe for concurrent use; every change is one atomic
// [BackoffStore.Update], so no count is lost between processes sharing a
// store. The zero Backoff returns [ErrNoStore]; create one with
// [NewBackoff].
type Backoff struct {
	store     BackoffStore
	clock     func() time.Time
	free      int
	baseDelay time.Duration
	maxDelay  time.Duration
	decay     time.Duration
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
// until all of them are free again. Attempts started with [Backoff.Attempt]
// and not yet resolved count as failures at the time they started. Blocked
// changes nothing; to check a credential, use [Backoff.Attempt] instead,
// which records the attempt in the same step.
//
// Blocked returns the first error from the store, wrapped; the result is
// then (true, 0, err), so a caller that ignores the error fails closed.
func (b *Backoff) Blocked(ctx context.Context, keys ...string) (blocked bool, retryAfter time.Duration, err error) {
	if b.store == nil {
		return true, 0, ErrNoStore
	}
	return b.blocked(ctx, b.store.Get, keys)
}

func (b *Backoff) blocked(ctx context.Context, get getFunc, keys []string) (blocked bool, retryAfter time.Duration, err error) {
	now := b.clock()
	for _, key := range keys {
		st, _, err := get(ctx, key)
		if err != nil {
			return true, 0, fmt.Errorf("ratelimit: backoff: read state: %w", err)
		}
		if wait := b.wait(st, now); wait > 0 {
			blocked = true
			retryAfter = max(retryAfter, wait)
		}
	}
	return blocked, retryAfter, nil
}

// Attempt starts a credential check for keys (a key given twice counts
// once). It refuses the attempt without recording anything while any key
// is blocked. Otherwise it records the attempt as pending under every key,
// which counts as a failure for every other attempt until it is resolved,
// and then checks again: if another attempt started in between (the
// store's Started counter moved by more than this attempt) and the others
// now put the key into a delay, it withdraws the attempt and refuses it.
// So within the schedule, parallel guesses get no more tries than
// sequential ones, whichever processes they run in.
//
// When the returned [BackoffAttempt] is Allowed, check the credential and
// then call exactly one of [BackoffAttempt.Fail] and
// [BackoffAttempt.Succeed]. When it is not, refuse without checking and
// report its RetryAfter.
//
// With no keys there is nothing to throttle: Attempt returns a refused
// attempt and [ErrNoKeys], and records nothing.
//
// Attempt never returns nil. On an error from the store it withdraws what
// it recorded and returns a refused attempt and the errors, wrapped and
// joined, so a caller that ignores the error fails closed.
func (b *Backoff) Attempt(ctx context.Context, keys ...string) (*BackoffAttempt, error) {
	a := &BackoffAttempt{b: b}
	if b.store == nil {
		return a, ErrNoStore
	}
	keys = unique(keys)
	if len(keys) == 0 {
		return a, ErrNoKeys
	}
	now := b.clock()
	before := b.forgetBefore(now)

	// Check first, so that a blocked client costs reads only.
	prev := make([]BackoffState, len(keys))
	for i, key := range keys {
		st, ok, err := b.store.Get(ctx, key)
		if err != nil {
			return a, fmt.Errorf("ratelimit: backoff: read state: %w", err)
		}
		if ok && !stale(st, before) {
			prev[i] = st
		}
		if wait := b.wait(st, now); wait > 0 {
			a.RetryAfter = max(a.RetryAfter, wait)
		}
	}
	if a.RetryAfter > 0 {
		return a, nil
	}

	// Record, then check that no one else got in between the read and the
	// update. If someone did, their attempts count as failures now.
	var retry time.Duration
	for i, key := range keys {
		st, err := b.store.Update(ctx, key, BackoffUpdate{Now: now, ForgetBefore: before, Pending: 1})
		if err != nil {
			err = fmt.Errorf("ratelimit: backoff: update state: %w", err)
			return a, errors.Join(err, a.withdraw(ctx, now, b.store.Update))
		}
		a.keys = append(a.keys, key)
		// Started only grows, so a withdrawn attempt cannot hide one that
		// got in: the count of failures and pending attempts can.
		if st.Started != prev[i].Started+1 {
			retry = max(retry, b.Delay(count(st)-1))
		}
	}
	if retry > 0 {
		a.RetryAfter = retry
		err := a.withdraw(ctx, now, b.store.Update)
		return a, err
	}
	a.Allowed = true
	return a, nil
}

// BackoffAttempt is a credential check started with [Backoff.Attempt].
//
// A BackoffAttempt is not safe for concurrent use: resolve it from the
// goroutine that checks the credential.
type BackoffAttempt struct {
	// Allowed reports whether the credential may be checked. When it is
	// false, refuse the request without checking the credential.
	Allowed bool
	// RetryAfter is how long to wait before trying again when the attempt
	// is refused, suitable for a Retry-After header. It assumes that
	// attempts still in progress for the same keys fail.
	RetryAfter time.Duration

	b    *Backoff
	keys []string // keys holding this attempt as pending
	done bool
}

// Fail resolves an allowed attempt as a failure: under every key, the
// pending attempt becomes a failure recorded now. Fail and
// [BackoffAttempt.Succeed] do nothing on a refused attempt or after the
// first call.
//
// Fail tries every key and returns the store's errors, wrapped and joined.
// Pass a context that is not canceled with the client's request (for
// example [context.WithoutCancel] with a timeout): an attempt that is never
// resolved stays pending, which counts as a failure until the key decays.
func (a *BackoffAttempt) Fail(ctx context.Context) error {
	return a.fail(ctx, a.b.store.Update)
}

func (a *BackoffAttempt) fail(ctx context.Context, update updateFunc) error {
	if a.done || !a.Allowed {
		return nil
	}
	a.done = true
	now := a.b.clock()
	u := BackoffUpdate{Now: now, ForgetBefore: a.b.forgetBefore(now), Failures: 1, Pending: -1}
	var errs []error
	for _, key := range a.keys {
		if _, err := update(ctx, key, u); err != nil {
			errs = append(errs, fmt.Errorf("ratelimit: backoff: update state: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Succeed resolves an allowed attempt as a success: it withdraws the
// pending attempt from every key, so the attempt does not count, and then
// forgets every failure of the reset keys, as [Backoff.Reset] does.
//
// Reset only the keys the success proves something about: the account key,
// not the network key, or an attacker could clear their network's failures
// by logging in to an account of their own between guesses.
//
// Succeed tries every key and returns the store's errors, wrapped and
// joined. Like [BackoffAttempt.Fail], it does nothing on a refused attempt
// or after the first call, and needs a context that outlives the client's
// request.
func (a *BackoffAttempt) Succeed(ctx context.Context, reset ...string) error {
	return a.succeed(ctx, a.b.store.Update, a.b.store.Reset, reset)
}

func (a *BackoffAttempt) succeed(ctx context.Context, update updateFunc, reset resetFunc, keys []string) error {
	if a.done || !a.Allowed {
		return nil
	}
	a.done = true
	errs := []error{a.withdraw(ctx, a.b.clock(), update)}
	for _, key := range keys {
		if err := reset(ctx, key); err != nil {
			errs = append(errs, fmt.Errorf("ratelimit: backoff: reset state: %w", err))
		}
	}
	return errors.Join(errs...)
}

// withdraw removes the pending attempt from every key that holds it.
func (a *BackoffAttempt) withdraw(ctx context.Context, now time.Time, update updateFunc) error {
	u := BackoffUpdate{Now: now, ForgetBefore: a.b.forgetBefore(now), Pending: -1}
	var errs []error
	for _, key := range a.keys {
		if _, err := update(ctx, key, u); err != nil {
			errs = append(errs, fmt.Errorf("ratelimit: backoff: update state: %w", err))
		}
	}
	a.keys = nil
	return errors.Join(errs...)
}

// Fail records one failure for each of keys (a key given twice counts
// once), without checking whether a key is blocked. Use it to count
// failures that were not checked through [Backoff.Attempt]; after an
// allowed Attempt, call [BackoffAttempt.Fail] instead, or the failure
// counts twice.
//
// Fail tries every key even when one fails and returns the store's errors,
// wrapped and joined.
func (b *Backoff) Fail(ctx context.Context, keys ...string) error {
	if b.store == nil {
		return ErrNoStore
	}
	return b.fail(ctx, b.store.Update, keys)
}

func (b *Backoff) fail(ctx context.Context, update updateFunc, keys []string) error {
	now := b.clock()
	u := BackoffUpdate{Now: now, ForgetBefore: b.forgetBefore(now), Failures: 1}
	var errs []error
	for _, key := range unique(keys) {
		if _, err := update(ctx, key, u); err != nil {
			errs = append(errs, fmt.Errorf("ratelimit: backoff: update state: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Reset forgets the failures and pending attempts of each of keys. Call it
// after a success for the keys the success proves something about: the
// account key, not the network key, or an attacker could clear their
// network's failures by logging in to an account of their own.
//
// Reset tries every key and returns the store's errors, wrapped and joined.
func (b *Backoff) Reset(ctx context.Context, keys ...string) error {
	if b.store == nil {
		return ErrNoStore
	}
	return b.reset(ctx, b.store.Reset, keys)
}

func (b *Backoff) reset(ctx context.Context, reset resetFunc, keys []string) error {
	var errs []error
	for _, key := range keys {
		if err := reset(ctx, key); err != nil {
			errs = append(errs, fmt.Errorf("ratelimit: backoff: reset state: %w", err))
		}
	}
	return errors.Join(errs...)
}

// forgetBefore returns the cutoff before which a state has decayed: the
// decay, or the maximum delay if longer, so a key is never forgotten while
// it is blocked.
func (b *Backoff) forgetBefore(now time.Time) time.Time {
	return now.Add(-max(b.decay, b.maxDelay))
}

// wait returns how long st blocks its key at now. Pending attempts count
// as failures at the latest attempt. A clock that went backwards never
// makes the wait longer than the delay.
func (b *Backoff) wait(st BackoffState, now time.Time) time.Duration {
	d := b.Delay(count(st))
	if d <= 0 {
		return 0
	}
	last := st.LastFailure
	if st.Pending > 0 && st.LastAttempt.After(last) {
		last = st.LastAttempt
	}
	return min(last.Add(d).Sub(now), d)
}

// count returns the failures and pending attempts of st, each clamped to
// [0, maxCount].
func count(st BackoffState) int {
	return min(max(st.Failures, 0), maxCount) + min(max(st.Pending, 0), maxCount)
}

// unique returns keys without repeats, in order.
func unique(keys []string) []string {
	out := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}
