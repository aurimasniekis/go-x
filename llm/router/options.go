package router

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/core"
)

// Defaults of the zero [RetryPolicy] and [CooldownPolicy].
const (
	// DefaultMaxAttempts is the number of calls per candidate when
	// [RetryPolicy.MaxAttempts] is zero: the first call and two retries.
	DefaultMaxAttempts = 3
	// DefaultMaxRetryAfter is the longest Retry-After the router waits
	// for when [RetryPolicy.MaxRetryAfter] is zero.
	DefaultMaxRetryAfter = 30 * time.Second
	// DefaultCooldown is the cooldown after a failure when
	// [CooldownPolicy.Default] is zero.
	DefaultCooldown = 30 * time.Second
	// DefaultPersistentCooldown is the cooldown after an authentication,
	// permission or quota failure when [CooldownPolicy.Persistent] is zero.
	DefaultPersistentCooldown = 5 * time.Minute
	// DefaultMaxCooldown caps every cooldown when [CooldownPolicy.Max] is
	// zero.
	DefaultMaxCooldown = time.Hour
)

// Strategy orders the candidates of one priority group.
type Strategy uint8

// The strategies. The zero value is [Ordered].
const (
	// Ordered keeps the order the candidates were given in.
	Ordered Strategy = iota
	// Weighted shuffles the group at random, each candidate drawn with a
	// probability proportional to its [Candidate.Weight] among those left.
	Weighted
	// RoundRobin rotates the group by one position per request.
	RoundRobin
	// Cheapest sorts the group by the estimated cost of the request under
	// each [Candidate.Pricing]: the input is estimated as one token per
	// four bytes of text, the output as [core.Request.MaxOutputTokens] or
	// 1024 tokens. Candidates without pricing come last. Prices must be in
	// one currency.
	Cheapest
)

// Selector chooses and orders candidates for a request, replacing the
// priority and [Strategy] logic. It receives the candidates that passed the
// capability, cooldown and health filters, and returns the ones to try, in
// order. It may return a subset; names it does not know are ignored. It
// must not modify the slice it was given and may be called concurrently.
type Selector func(req *core.Request, candidates []Candidate) []Candidate

// RetryPolicy says how a candidate's transient failures are retried. The
// zero value retries up to [DefaultMaxAttempts] times in total with
// exponential backoff (see Backoff).
type RetryPolicy struct {
	// MaxAttempts is the number of calls per candidate, the first one
	// included; 1 disables retries. Zero means [DefaultMaxAttempts].
	MaxAttempts int
	// Backoff is the delay schedule between attempts. The zero value
	// means 500 ms, doubling, capped at 30 s, with up to half of each
	// delay randomly subtracted.
	Backoff backoff.Policy
	// MaxRetryAfter bounds a Retry-After the router will wait for: a
	// longer one means the candidate is not retried and the router fails
	// over instead. Zero means [DefaultMaxRetryAfter].
	MaxRetryAfter time.Duration
	// RetryAmbiguous allows replaying an attempt whose failure is
	// ambiguous (the provider may have processed the request): on the same
	// candidate and, for the failover kinds, on the next one. Off by
	// default, because replaying can double the work and the cost. It
	// is meant for idempotent requests.
	RetryAmbiguous bool
}

func (p RetryPolicy) validate() error {
	if p.MaxAttempts < 0 {
		return fmt.Errorf("%w: negative MaxAttempts", ErrInvalidOption)
	}
	if p.MaxRetryAfter < 0 {
		return fmt.Errorf("%w: negative MaxRetryAfter", ErrInvalidOption)
	}
	if err := p.Backoff.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	return nil
}

// resolved returns p with every default filled in.
func (p RetryPolicy) resolved() RetryPolicy {
	if p.MaxAttempts == 0 {
		p.MaxAttempts = DefaultMaxAttempts
	}
	if p.MaxRetryAfter == 0 {
		p.MaxRetryAfter = DefaultMaxRetryAfter
	}
	if p.Backoff == (backoff.Policy{}) {
		p.Backoff = backoff.Policy{Base: 500 * time.Millisecond, Max: 30 * time.Second, Factor: 2, Jitter: 0.5}
	}
	return p
}

// CooldownPolicy says how long a failing candidate is left alone. A
// provider's Retry-After, when present, replaces the duration chosen here
// (still capped by Max). Only failures that point at the candidate start a
// cooldown: rate limits, quota, overload, upstream, network, timeout,
// authentication and permission errors, not bad requests or cancellations.
// A success ends the cooldown.
type CooldownPolicy struct {
	// Disabled turns cooldowns off.
	Disabled bool
	// Default is the cooldown for transient failures. Zero means
	// [DefaultCooldown].
	Default time.Duration
	// Persistent is the cooldown for failures that will not clear soon:
	// authentication, permission and quota exhaustion. Zero means
	// [DefaultPersistentCooldown].
	Persistent time.Duration
	// Max caps every cooldown, a Retry-After included. Zero means
	// [DefaultMaxCooldown].
	Max time.Duration
}

func (p CooldownPolicy) validate() error {
	if p.Default < 0 || p.Persistent < 0 || p.Max < 0 {
		return fmt.Errorf("%w: negative cooldown", ErrInvalidOption)
	}
	return nil
}

func (p CooldownPolicy) resolved() CooldownPolicy {
	if p.Default == 0 {
		p.Default = DefaultCooldown
	}
	if p.Persistent == 0 {
		p.Persistent = DefaultPersistentCooldown
	}
	if p.Max == 0 {
		p.Max = DefaultMaxCooldown
	}
	return p
}

// Status is what a [Health] source reports about a candidate. The zero
// value means available.
type Status struct {
	// Unavailable excludes the candidate while it is true.
	Unavailable bool
	// Until is when an unavailable candidate is expected back. When it is
	// not zero and has passed, the status is ignored.
	Until time.Time
	// Remaining is the fraction of quota or budget left in [0, 1], when
	// the source knows. The router does not act on it; it is for
	// observers and [Router.Status].
	Remaining *float64
	// Reason explains an unavailable status.
	Reason string
}

// Health reports whether candidates can be used, from information the
// router does not have, such as a quota or balance poller. It is called for
// every candidate of every request and must be fast and safe for concurrent
// use.
type Health interface {
	// Health returns the status of the candidate with this name.
	Health(candidate string) Status
}

// Limiter limits how often a candidate is called. The router asks before
// each attempt and skips a candidate that is denied. It must be safe for
// concurrent use. [TokenBucket] is the ready-made implementation.
type Limiter interface {
	// Allow reports whether a request to the candidate may start at now,
	// and consumes its share when it does. When it does not, retryIn is
	// when to ask again, or zero if unknown.
	Allow(candidate string, now time.Time) (ok bool, retryIn time.Duration)
}

type config struct {
	name     string
	strategy Strategy
	selector Selector
	retry    RetryPolicy
	failover map[core.ErrorKind]bool
	cooldown CooldownPolicy
	health   Health
	limiter  Limiter
	clock    clock.Clock
	rnd      func() float64
	observer func(Decision)
	logger   *slog.Logger
	err      error
}

// Option configures a [Router].
type Option func(*config)

func (c *config) fail(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
	}
}

// DefaultFailoverKinds returns the error kinds a router fails over on by
// default: rate_limited, quota_exhausted, overloaded, upstream,
// authentication, permission, unsupported, not_found, timeout, protocol and
// network. Not included are invalid_request, context_length,
// content_filter and canceled, which another candidate would most likely
// meet again (or which the caller caused).
func DefaultFailoverKinds() []core.ErrorKind {
	return []core.ErrorKind{
		core.ErrorKindRateLimited, core.ErrorKindQuotaExhausted, core.ErrorKindOverloaded,
		core.ErrorKindUpstream, core.ErrorKindAuthentication, core.ErrorKindPermission,
		core.ErrorKindUnsupported, core.ErrorKindNotFound, core.ErrorKindTimeout,
		core.ErrorKindProtocol, core.ErrorKindNetwork,
	}
}

// WithName sets the router's [Router.Name]. The default is "router".
func WithName(name string) Option {
	return func(c *config) {
		if name == "" {
			c.fail("empty name")
			return
		}
		c.name = name
	}
}

// WithStrategy sets how candidates of equal priority are ordered. The
// default is [Ordered].
func WithStrategy(s Strategy) Option {
	return func(c *config) {
		if s > Cheapest {
			c.fail("unknown strategy %d", s)
			return
		}
		c.strategy = s
	}
}

// WithSelector replaces priority and strategy ordering with f. A nil f
// restores the default.
func WithSelector(f Selector) Option { return func(c *config) { c.selector = f } }

// WithRetry sets the retry policy; see [RetryPolicy] for the defaults.
func WithRetry(p RetryPolicy) Option {
	return func(c *config) {
		if err := p.validate(); err != nil && c.err == nil {
			c.err = err
			return
		}
		c.retry = p
	}
}

// WithFailover sets the error kinds the router fails over on, replacing
// [DefaultFailoverKinds]. With no kinds, failover is off. Ambiguous
// failures are still not replayed unless [RetryPolicy.RetryAmbiguous] is
// set.
func WithFailover(kinds ...core.ErrorKind) Option {
	return func(c *config) {
		c.failover = make(map[core.ErrorKind]bool, len(kinds))
		for _, k := range kinds {
			c.failover[k] = true
		}
	}
}

// WithCooldown sets the cooldown policy; see [CooldownPolicy] for the
// defaults.
func WithCooldown(p CooldownPolicy) Option {
	return func(c *config) {
		if err := p.validate(); err != nil && c.err == nil {
			c.err = err
			return
		}
		c.cooldown = p
	}
}

// WithHealth sets an external health source. The default is none.
func WithHealth(h Health) Option { return func(c *config) { c.health = h } }

// WithLimiter sets a limiter. The default is none.
func WithLimiter(l Limiter) Option { return func(c *config) { c.limiter = l } }

// WithClock sets the clock for time and for the waits between retries.
// The default is [clock.System].
func WithClock(clk clock.Clock) Option {
	return func(c *config) {
		if clk == nil {
			c.fail("nil clock")
			return
		}
		c.clock = clk
	}
}

// WithRand sets the source of randomness, used for backoff jitter and by
// [Weighted]. It must return numbers in [0, 1) and is called under a
// lock, so it need not be safe for concurrent use. The default is
// math/rand/v2.
func WithRand(rnd func() float64) Option {
	return func(c *config) {
		if rnd == nil {
			c.fail("nil rand")
			return
		}
		c.rnd = rnd
	}
}

// WithObserver sets a function called with the [Decision] of every call
// when it ends, successful or not (for a stream, when the stream ends).
// It runs on the calling goroutine and must not block for long.
func WithObserver(f func(Decision)) Option { return func(c *config) { c.observer = f } }

// WithLogger sets a logger for failovers, retries and cooldowns, at debug
// and warn levels. The default is silent.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }
