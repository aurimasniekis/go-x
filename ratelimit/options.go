package ratelimit

import (
	"fmt"
	"math"
	"time"
)

// Defaults used when the matching option is not given.
const (
	// DefaultMaxKeys is the number of keys a [Bucket] or [Window] tracks
	// before new keys share one overflow entry. Each tracked key costs
	// roughly 100 bytes plus the key itself.
	DefaultMaxKeys = 100_000

	// DefaultFree is the number of failures a [Backoff] forgives before it
	// starts to delay.
	DefaultFree = 3

	// DefaultBaseDelay is the delay a [Backoff] imposes after the first
	// failure past the free ones. Each further failure doubles it.
	DefaultBaseDelay = time.Second

	// DefaultMaxDelay caps the delay a [Backoff] imposes.
	DefaultMaxDelay = 15 * time.Minute

	// DefaultDecay is how long a [Backoff] remembers failures for a key
	// after the most recent one.
	DefaultDecay = 24 * time.Hour
)

// Forever is the retry-after duration returned for a request that can never
// succeed, such as [Bucket.AllowN] with n larger than the burst, or a bucket
// that never refills.
const Forever = time.Duration(math.MaxInt64)

// sweepInterval is the shortest time between two sweeps of a full key map,
// which bounds the cost of a flood of new keys.
const sweepInterval = time.Second

// Option configures a [Bucket], a [Window] or a [Backoff]. Each option
// says which of them it applies to; the others ignore it.
type Option func(*config)

type config struct {
	clock     func() time.Time
	maxKeys   int
	ceiling   bool
	ceilRate  float64
	ceilBurst int
	free      int
	baseDelay time.Duration
	maxDelay  time.Duration
	decay     time.Duration
}

func newConfig(opts []Option) config {
	c := config{
		clock:     time.Now,
		maxKeys:   DefaultMaxKeys,
		free:      DefaultFree,
		baseDelay: DefaultBaseDelay,
		maxDelay:  DefaultMaxDelay,
		decay:     DefaultDecay,
	}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return c
}

// WithClock sets the function that reads the current time. It applies to
// every type; the default is [time.Now]. Tests pass a fake clock so that
// limits can be checked without sleeping. A nil clock keeps the default.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.clock = now
		}
	}
}

// WithMaxKeys bounds the number of keys a [Bucket] or [Window] tracks; the
// default is [DefaultMaxKeys]. When the limit is reached, entries that hold
// no information (a full bucket, an expired window) are swept, at most once
// a second. If none can be dropped, new keys share one overflow entry with
// the same limits, so a flood of new keys never resets the state of keys
// already tracked.
//
// WithMaxKeys panics if n is less than 1.
func WithMaxKeys(n int) Option {
	if n < 1 {
		panic(fmt.Sprintf("ratelimit: WithMaxKeys(%d): must be at least 1", n))
	}
	return func(c *config) { c.maxKeys = n }
}

// WithCeiling adds a shared bucket to a [Bucket]: every request also takes
// tokens from it, so the sum of all keys cannot exceed rate per second with
// bursts of burst. Use it to cap an endpoint's total load while still
// limiting each key. Without it there is no shared limit.
//
// WithCeiling panics on the same invalid values as [NewBucket].
func WithCeiling(rate float64, burst int) Option {
	checkBucket("WithCeiling", rate, burst)
	return func(c *config) {
		c.ceiling = true
		c.ceilRate = rate
		c.ceilBurst = burst
	}
}

// WithFree sets how many failures a [Backoff] forgives before delaying; the
// default is [DefaultFree].
//
// WithFree panics if n is negative.
func WithFree(n int) Option {
	if n < 0 {
		panic(fmt.Sprintf("ratelimit: WithFree(%d): must not be negative", n))
	}
	return func(c *config) { c.free = n }
}

// WithBaseDelay sets the delay of a [Backoff] after the first failure past
// the free ones; the default is [DefaultBaseDelay].
//
// WithBaseDelay panics if d is not positive.
func WithBaseDelay(d time.Duration) Option {
	if d <= 0 {
		panic(fmt.Sprintf("ratelimit: WithBaseDelay(%v): must be positive", d))
	}
	return func(c *config) { c.baseDelay = d }
}

// WithMaxDelay caps the delay of a [Backoff]; the default is
// [DefaultMaxDelay]. [NewBackoff] panics if it is below the base delay.
//
// WithMaxDelay panics if d is not positive.
func WithMaxDelay(d time.Duration) Option {
	if d <= 0 {
		panic(fmt.Sprintf("ratelimit: WithMaxDelay(%v): must be positive", d))
	}
	return func(c *config) { c.maxDelay = d }
}

// WithDecay sets how long a [Backoff] remembers the failures of a key after
// its most recent failure or attempt; the default is [DefaultDecay]. A key
// is never forgotten while it could still be blocked, so a decay shorter
// than the maximum delay acts as the maximum delay.
//
// WithDecay panics if d is not positive.
func WithDecay(d time.Duration) Option {
	if d <= 0 {
		panic(fmt.Sprintf("ratelimit: WithDecay(%v): must be positive", d))
	}
	return func(c *config) { c.decay = d }
}

// durationOf converts seconds to a duration, rounding up so that a caller
// who waits the returned time is never early, and saturating at [Forever].
func durationOf(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	ns := math.Ceil(seconds * float64(time.Second))
	if ns >= float64(math.MaxInt64) || math.IsNaN(ns) {
		return Forever
	}
	return time.Duration(ns)
}
