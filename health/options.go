package health

import (
	"log/slog"
	"time"
)

// Defaults used by [New] and [Checker.Run].
const (
	// DefaultCacheTTL is how long an evaluation is reused, so an
	// unauthenticated readiness endpoint cannot multiply the load on
	// the dependencies it checks.
	DefaultCacheTTL = time.Second
	// DefaultTimeout bounds a check that sets no Timeout of its own.
	DefaultTimeout = 2 * time.Second
	// DefaultInterval is the refresh interval of [Checker.Run] when it is
	// given none.
	DefaultInterval = 15 * time.Second
)

// Clock is the time source a [Checker] uses for timestamps, durations, the
// cache and [Checker.Run]. The go-x clock module's clocks satisfy it.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// After returns a channel that receives once d has elapsed.
	After(d time.Duration) <-chan time.Time
}

type systemClock struct{}

// Now returns the wall-clock time in UTC.
func (systemClock) Now() time.Time { return time.Now().UTC() }

// After is time.After.
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

type config struct {
	cacheTTL       time.Duration
	timeout        time.Duration
	degradedStatus int
	details        bool
	clock          Clock
	logger         *slog.Logger
}

// Option changes a default of [New].
type Option func(*config)

// WithCacheTTL sets how long an evaluation is reused by
// [Checker.Evaluate] and the handlers. Zero or less disables caching.
// The default is [DefaultCacheTTL].
func WithCacheTTL(d time.Duration) Option {
	return func(c *config) { c.cacheTTL = d }
}

// WithTimeout sets the timeout of checks that set none. Zero or less keeps
// the default, [DefaultTimeout].
func WithTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithDegradedStatus sets the HTTP status the readiness and details
// handlers answer while degraded. The default, 200, keeps a degraded
// instance in rotation; 503 takes it out. Only 2xx and 5xx codes make sense
// for a probe; any other code (redirects, client errors, out of range) is
// ignored and the default stays.
func WithDegradedStatus(code int) Option {
	return func(c *config) {
		if (code >= 200 && code <= 299) || (code >= 500 && code <= 599) {
			c.degradedStatus = code
		}
	}
}

// WithDetails makes the public readiness handler include error details,
// which may name paths and hosts. Use it in development only; in
// production mount [Checker.Details] behind authentication instead.
func WithDetails() Option {
	return func(c *config) { c.details = true }
}

// WithClock sets the time source. The default is the system clock in UTC.
// A nil clock keeps the default. A clock whose Now never advances (a frozen
// fake) never expires the cache; advance it, or use WithCacheTTL(0).
func WithClock(clk Clock) Option {
	return func(c *config) {
		if clk != nil {
			c.clock = clk
		}
	}
}

// WithLogger logs check transitions: a warning when a check starts failing
// or degrading (with its code and detail) and an info record when it
// recovers. Unchanged results are not logged again. Without it the
// checker logs nothing.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}
