package backoff

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Defaults used for the zero fields of a [Policy].
const (
	// DefaultBase is the delay after the first failure when [Policy.Base]
	// is zero.
	DefaultBase = time.Second
	// DefaultMax is the cap on every delay when [Policy.Max] is zero.
	DefaultMax = 5 * time.Minute
	// DefaultFactor is the growth per failure when [Policy.Factor] is zero.
	DefaultFactor = 2.0
)

// ErrInvalidPolicy is returned, wrapped, by [Policy.Validate] and [Retry]
// when a [Policy] field is out of range.
var ErrInvalidPolicy = errors.New("backoff: invalid policy")

// Policy is an exponential backoff schedule with a cap and optional jitter.
// The delay after the n-th consecutive failure is
//
//	d = min(Base * Factor^(n-1), Max)
//
// and jitter then subtracts a random part of it: the result lies in
// [d*(1-Jitter), d], so it never exceeds Max. Jitter 0.5 is "equal jitter"
// (a delay between d/2 and d), Jitter 1 is "full jitter" (between 0 and d).
//
// The zero Policy is ready to use: zero fields take [DefaultBase],
// [DefaultMax] and [DefaultFactor]; a zero Jitter means no jitter. Spread
// the retries of many clients over time by setting Jitter; without it they
// retry in lockstep.
//
// A Policy is a plain value: copy it freely and share it between
// goroutines.
type Policy struct {
	// Base is the delay after the first failure. Zero means DefaultBase.
	Base time.Duration
	// Max caps every delay, before jitter. Zero means DefaultMax.
	Max time.Duration
	// Factor multiplies the delay after each further failure; it must be
	// at least 1 (1 keeps the delay constant). Zero means DefaultFactor.
	Factor float64
	// Jitter is the largest fraction of the delay that is randomly
	// subtracted, in [0, 1]. Zero means no jitter.
	Jitter float64
}

// Validate reports whether every field of p is in range. It returns an
// error wrapping [ErrInvalidPolicy] when Base or Max is negative, Max is
// below Base (both after defaults), Factor is NaN or below 1 (and not
// zero), or Jitter is NaN or outside [0, 1].
func (p Policy) Validate() error {
	switch {
	case p.Base < 0:
		return fmt.Errorf("%w: negative base %v", ErrInvalidPolicy, p.Base)
	case p.Max < 0:
		return fmt.Errorf("%w: negative max %v", ErrInvalidPolicy, p.Max)
	case p.Factor != 0 && !(p.Factor >= 1):
		return fmt.Errorf("%w: factor %v is below 1", ErrInvalidPolicy, p.Factor)
	case !(p.Jitter >= 0 && p.Jitter <= 1):
		return fmt.Errorf("%w: jitter %v is outside [0, 1]", ErrInvalidPolicy, p.Jitter)
	}
	if n := p.withDefaults(); n.Max < n.Base {
		return fmt.Errorf("%w: max %v is below base %v", ErrInvalidPolicy, n.Max, n.Base)
	}
	return nil
}

// Delay returns how long to wait after attempt consecutive failures before
// trying again: attempt 1 is the wait after the first failure. An attempt
// below 1 counts as 1. The result is never negative and never above Max.
//
// rnd supplies the jitter and must return a number in [0, 1); values
// outside that range are clamped. A nil rnd uses math/rand/v2. Pass a
// fixed function, such as func() float64 { return 0 }, for a
// deterministic delay; 0 gives the full delay and values near 1 the
// shortest one. rnd is not called when Jitter is zero.
//
// Delay does not validate p: out-of-range fields are clamped (negative
// durations to their defaults, Factor below 1 to 1, Jitter into [0, 1])
// and a Max below Base caps the delay at Max. Call [Policy.Validate] to
// reject such a policy instead.
func (p Policy) Delay(attempt int, rnd func() float64) time.Duration {
	n := p.withDefaults()
	attempt = max(attempt, 1)

	d := n.Max
	if exp := float64(n.Base) * math.Pow(n.Factor, float64(attempt-1)); exp < float64(n.Max) {
		d = time.Duration(exp)
	}
	if n.Jitter == 0 || d == 0 {
		return d
	}

	var r float64
	if rnd == nil {
		r = rand.Float64() //nolint:gosec // jitter spreads retries; it needs no cryptographic randomness
	} else {
		r = rnd()
	}
	switch {
	case !(r > 0): // also NaN
		return d
	case r >= 1:
		r = math.Nextafter(1, 0)
	}
	return max(d-time.Duration(float64(d)*n.Jitter*r), 0)
}

// withDefaults returns p with zero fields set to their defaults and
// out-of-range fields clamped.
func (p Policy) withDefaults() Policy {
	if p.Base <= 0 {
		p.Base = DefaultBase
	}
	if p.Max <= 0 {
		p.Max = DefaultMax
	}
	switch {
	case p.Factor == 0:
		p.Factor = DefaultFactor
	case !(p.Factor >= 1): // also NaN
		p.Factor = 1
	}
	switch {
	case !(p.Jitter > 0): // also NaN
		p.Jitter = 0
	case p.Jitter > 1:
		p.Jitter = 1
	}
	return p
}
