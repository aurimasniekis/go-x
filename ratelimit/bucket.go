package ratelimit

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// Bucket is an in-memory token bucket per key. Each key starts with burst
// tokens and gains rate tokens per second up to burst; a request takes
// tokens and is refused when too few are left. Use it to limit how fast one
// client can call an endpoint: login and MFA forms, OAuth endpoints,
// webhooks.
//
// Memory is bounded by [WithMaxKeys]; see there for what happens when a
// flood of new keys arrives. [WithCeiling] adds a limit shared by all keys.
// State lives only in this process and is lost on restart; for credential
// guessing use the persistent [Backoff].
//
// A Bucket is safe for concurrent use and must not be copied after first
// use. The zero Bucket refuses every request; create one with [NewBucket].
type Bucket struct {
	mu        sync.Mutex
	lim       limit
	clock     func() time.Time
	maxKeys   int
	keys      map[string]*tokens
	overflow  *tokens
	ceiling   *limit
	ceilState tokens
	lastSweep time.Time
	swept     bool
}

// limit is a rate and a capacity.
type limit struct {
	rate  float64
	burst float64
}

// tokens is the state of one bucket.
type tokens struct {
	n     float64
	last  time.Time
	until time.Time // paused until then; the zero time means not paused
}

// refill adds the tokens earned since st.last. A clock that went backwards
// earns nothing and leaves st.last alone, so the time is not earned again
// when the clock returns.
func (l limit) refill(st *tokens, now time.Time) {
	if elapsed := now.Sub(st.last); elapsed > 0 {
		st.n = math.Min(l.burst, st.n+elapsed.Seconds()*l.rate)
		st.last = now
	}
}

// wait returns how long until st holds n tokens.
func (l limit) wait(st *tokens, n float64) time.Duration {
	if st.n >= n {
		return 0
	}
	if l.rate <= 0 {
		return Forever
	}
	return durationOf((n - st.n) / l.rate)
}

func (l limit) full(now time.Time) tokens { return tokens{n: l.burst, last: now} }

func checkBucket(fn string, rate float64, burst int) {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
		panic(fmt.Sprintf("ratelimit: %s: rate %v must be a finite number >= 0", fn, rate))
	}
	if burst < 1 {
		panic(fmt.Sprintf("ratelimit: %s: burst %d must be at least 1", fn, burst))
	}
}

// NewBucket returns a token bucket that allows rate requests per second per
// key, with bursts of up to burst requests. Options: [WithClock],
// [WithMaxKeys], [WithCeiling].
//
// A rate of 0 never refills: each key gets burst requests in total. A key
// that has taken a token is then never full again, so it is never swept
// (see [WithMaxKeys]); once the Bucket tracks its maximum number of such
// keys, every new key shares the overflow entry, which is also never
// refilled, for the life of the Bucket.
//
// NewBucket panics if rate is negative, NaN or infinite, or burst is less
// than 1.
func NewBucket(rate float64, burst int, opts ...Option) *Bucket {
	checkBucket("NewBucket", rate, burst)
	c := newConfig(opts)
	b := &Bucket{
		lim:     limit{rate: rate, burst: float64(burst)},
		clock:   c.clock,
		maxKeys: c.maxKeys,
		keys:    make(map[string]*tokens),
	}
	if c.ceiling {
		b.ceiling = &limit{rate: c.ceilRate, burst: float64(c.ceilBurst)}
		b.ceilState = b.ceiling.full(c.clock())
	}
	return b
}

// Allow takes one token for key. It reports whether the request may
// proceed and, when it may not, how long to wait before retrying (suitable
// for a Retry-After header). Allow is AllowN(key, 1).
func (b *Bucket) Allow(key string) (ok bool, retryAfter time.Duration) {
	return b.AllowN(key, 1)
}

// AllowN takes n tokens for key, all or nothing. It reports whether the
// request may proceed and, when it may not, how long until it would. A
// refused request takes nothing.
//
// An n of zero or less is always allowed and takes nothing. An n larger
// than the burst (or than the ceiling's burst), NaN or infinite can never
// succeed: AllowN returns false and [Forever].
func (b *Bucket) AllowN(key string, n float64) (ok bool, retryAfter time.Duration) {
	ok, retryAfter, _ = b.take(key, n)
	return ok, retryAfter
}

// Reserve takes one token for key like [Bucket.Allow] and also returns a
// refund function that gives the token back. Use it to count only some
// outcomes: reserve before the work, refund when the outcome should not
// count (for example a successful login, when only failures should be
// limited). Refund may be called any number of times; only the first call
// has an effect, and the bucket never grows past its burst. When ok is
// false, refund does nothing.
func (b *Bucket) Reserve(key string) (refund func(), retryAfter time.Duration, ok bool) {
	ok, retryAfter, ent := b.take(key, 1)
	if !ok {
		return func() {}, retryAfter, false
	}
	var once sync.Once
	return func() { once.Do(func() { b.refund(key, ent) }) }, 0, true
}

// take implements AllowN and reports whether the overflow entry was used.
func (b *Bucket) take(key string, n float64) (bool, time.Duration, bool) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return false, Forever, false
	}
	if n <= 0 {
		return true, 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.lim.burst || (b.ceiling != nil && n > b.ceiling.burst) {
		return false, Forever, false
	}
	now := b.clock()
	st, isNew, overflow := b.lookup(key, now)
	wait := b.waitFor(st, n, now)
	if wait > 0 {
		return false, wait, overflow
	}
	st.n -= n
	if b.ceiling != nil {
		b.ceilState.n -= n
	}
	if isNew {
		b.keys[key] = st
	}
	return true, 0, overflow
}

// waitFor returns how long until st (and the ceiling) hold n tokens and st
// is not paused, refilling both first.
func (b *Bucket) waitFor(st *tokens, n float64, now time.Time) time.Duration {
	b.lim.refill(st, now)
	wait := b.lim.wait(st, n)
	if b.ceiling != nil {
		b.ceiling.refill(&b.ceilState, now)
		wait = max(wait, b.ceiling.wait(&b.ceilState, n))
	}
	return max(wait, st.pausedFor(now))
}

// pausedFor returns how long st stays paused after now.
func (st *tokens) pausedFor(now time.Time) time.Duration {
	if st.until.After(now) {
		return st.until.Sub(now)
	}
	return 0
}

// ReadyAt reports when one token will be available for key: the current
// time if one is available now, and otherwise the time the key's refill, the
// ceiling and any [Bucket.Pause] allow. ok is false if that never happens:
// the rate is 0 and the bucket has no token left. ReadyAt takes nothing and
// is the same check as [Bucket.Allow] without the take, so a caller that
// sleeps until ReadyAt and then calls Allow succeeds unless others took the
// token meanwhile. The zero Bucket returns (time.Time{}, false).
func (b *Bucket) ReadyAt(key string) (at time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clock == nil || b.lim.burst < 1 {
		return time.Time{}, false
	}
	now := b.clock()
	st, _, _ := b.lookup(key, now)
	wait := b.waitFor(st, 1, now)
	if wait == Forever {
		return time.Time{}, false
	}
	return now.Add(wait), true
}

// Pause blocks key for d from now, whatever tokens it holds: until then
// [Bucket.Allow] and its relatives refuse it with the remaining time, and
// [Bucket.ReadyAt] reports the end of the pause. Use it to obey a limit
// the other side tells you about, such as a Retry-After. A pause only ever
// extends: pausing for less than what remains changes nothing, and so does
// a d of zero or less. Tokens keep refilling during the pause. A paused key
// is never swept, so a pause survives a flood of new keys; if the Bucket
// already tracks [WithMaxKeys] keys and key is new, the pause goes on the
// shared overflow entry, as for [Bucket.Allow]. Pause does nothing on the
// zero Bucket.
func (b *Bucket) Pause(key string, d time.Duration) {
	if d <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clock == nil || b.keys == nil {
		return
	}
	now := b.clock()
	st, isNew, _ := b.lookup(key, now)
	if until := now.Add(d); until.After(st.until) {
		st.until = until
	}
	if isNew {
		b.keys[key] = st
	}
}

// lookup returns the state for key. A new key's state is not stored yet;
// isNew tells the caller to store it once a token is taken. When the map is
// full and nothing can be swept, the shared overflow state is returned.
func (b *Bucket) lookup(key string, now time.Time) (st *tokens, isNew, overflow bool) {
	if st, ok := b.keys[key]; ok {
		return st, false, false
	}
	if len(b.keys) >= b.maxKeys {
		b.sweep(now)
	}
	if len(b.keys) >= b.maxKeys {
		if b.overflow == nil {
			full := b.lim.full(now)
			b.overflow = &full
		}
		return b.overflow, false, true
	}
	full := b.lim.full(now)
	return &full, true, false
}

// sweep drops keys whose bucket is full again: they are indistinguishable
// from keys never seen, so dropping them loses nothing.
func (b *Bucket) sweep(now time.Time) {
	if b.swept && now.Sub(b.lastSweep) < sweepInterval {
		return
	}
	b.swept, b.lastSweep = true, now
	for k, st := range b.keys {
		b.lim.refill(st, now)
		if st.n >= b.lim.burst && st.pausedFor(now) == 0 {
			delete(b.keys, k)
		}
	}
	if b.overflow != nil {
		b.lim.refill(b.overflow, now)
		if b.overflow.n >= b.lim.burst && b.overflow.pausedFor(now) == 0 {
			b.overflow = nil
		}
	}
}

func (b *Bucket) refund(key string, overflow bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	give := func(l limit, st *tokens) {
		l.refill(st, now)
		st.n = math.Min(l.burst, st.n+1)
	}
	switch {
	case overflow && b.overflow != nil:
		give(b.lim, b.overflow)
	case !overflow:
		if st, ok := b.keys[key]; ok {
			give(b.lim, st)
		}
	}
	if b.ceiling != nil {
		give(*b.ceiling, &b.ceilState)
	}
}
