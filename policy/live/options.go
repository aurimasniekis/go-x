package live

import (
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
)

const (
	// DefaultMaxAge is the maximum age without [WithMaxAge].
	DefaultMaxAge = time.Minute

	// DefaultLoadTimeout is the load timeout without [WithLoadTimeout].
	DefaultLoadTimeout = 10 * time.Second

	// intervalJitter is the fraction of the interval randomly subtracted
	// from each wait, so that many processes do not load in step.
	intervalJitter = 0.2
)

// Option configures a [Value] built by [New].
type Option func(*config)

type config struct {
	clock       clock.Clock
	rnd         func() float64
	maxAge      time.Duration
	loadTimeout time.Duration
	interval    time.Duration
	intervalSet bool
	retry       backoff.Policy
	retrySet    bool
}

// WithMaxAge sets how old a value may be before it is no longer served. It
// must be positive. The default is [DefaultMaxAge].
func WithMaxAge(d time.Duration) Option {
	return func(c *config) { c.maxAge = d }
}

// WithInterval sets how long [Value.Run] waits after a successful load before
// it loads again; each wait is shortened by up to a fifth at random. It must
// be positive and shorter than the maximum age. The default is a quarter of
// the maximum age.
func WithInterval(d time.Duration) Option {
	return func(c *config) { c.interval, c.intervalSet = d, true }
}

// WithBackoff sets how long [Value.Run] waits after failed loads. The policy
// must pass [backoff.Policy.Validate] and is used as given. The default
// starts at one second (or the interval, if shorter), doubles up to the
// interval and has a jitter of one half.
func WithBackoff(p backoff.Policy) Option {
	return func(c *config) { c.retry, c.retrySet = p, true }
}

// WithLoadTimeout sets the longest a load may take, counted from its start:
// after that its context is canceled and the load counts as failed, though a
// late answer still applies. A late answer does not end staleness (see
// [Value.Get]). It is also the longest [Value.Run] and
// [Value.GetFresh] wait, including the wait for a load already in progress; a
// caller that gives up does not shorten the time of a load. It must be
// positive. The default is [DefaultLoadTimeout].
func WithLoadTimeout(d time.Duration) Option {
	return func(c *config) { c.loadTimeout = d }
}

// WithClock sets the clock that gives the time and the timers. It must not be
// nil. The default is [clock.System].
func WithClock(cl clock.Clock) Option {
	return func(c *config) { c.clock = cl }
}

// WithRand sets the source of jitter, a function returning numbers in [0, 1).
// The default, also used for nil, is math/rand/v2.
func WithRand(rnd func() float64) Option {
	return func(c *config) { c.rnd = rnd }
}

func newConfig(opts []Option) (config, error) {
	c := config{
		clock:       clock.System(),
		maxAge:      DefaultMaxAge,
		loadTimeout: DefaultLoadTimeout,
	}
	for _, opt := range opts {
		opt(&c)
	}

	switch {
	case c.clock == nil:
		return c, fmt.Errorf("%w: nil clock", ErrInvalidOption)
	case c.maxAge <= 0:
		return c, fmt.Errorf("%w: maximum age %v is not positive", ErrInvalidOption, c.maxAge)
	case c.loadTimeout <= 0:
		return c, fmt.Errorf("%w: load timeout %v is not positive", ErrInvalidOption, c.loadTimeout)
	}

	if !c.intervalSet {
		c.interval = max(c.maxAge/4, 1)
	} else if c.interval <= 0 || c.interval >= c.maxAge {
		return c, fmt.Errorf("%w: interval %v is not between 0 and the maximum age %v",
			ErrInvalidOption, c.interval, c.maxAge)
	}

	if !c.retrySet {
		c.retry = backoff.Policy{Base: min(time.Second, c.interval), Max: c.interval, Jitter: 0.5}
	} else if err := c.retry.Validate(); err != nil {
		return c, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}

	return c, nil
}

// refresh is the delay policy between successful loads.
func (c *config) refresh() backoff.Policy {
	return backoff.Policy{Base: c.interval, Max: c.interval, Factor: 1, Jitter: intervalJitter}
}
