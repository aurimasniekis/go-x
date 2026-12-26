package jobs

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

// Defaults used when the matching option or field is not set.
const (
	// DefaultConcurrency is how many handlers Run runs at the same time.
	DefaultConcurrency = 4
	// DefaultPollInterval is how long Run waits for new work when nothing
	// wakes it.
	DefaultPollInterval = 5 * time.Second
	// DefaultLeaseGrace is added to a kind's timeout to get its lease.
	DefaultLeaseGrace = 30 * time.Second
	// DefaultShutdownTimeout is how long running handlers get to finish
	// after Run's context ends.
	DefaultShutdownTimeout = 30 * time.Second
	// DefaultMaxAttempts is the attempt limit of a Spec without MaxAttempts.
	DefaultMaxAttempts = 5
	// DefaultTimeout is the handler timeout of a Spec without Timeout.
	DefaultTimeout = 5 * time.Minute
)

// Clock is the time source of a Runner, of Periodic and of a Scheduler: the current time and a
// one-shot timer. The Clock interface of github.com/aurimasniekis/go-x/clock
// satisfies it; the system clock is the default. Times a Clock returns are
// stored as UTC.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// After returns a channel that receives a time once d has elapsed.
	After(d time.Duration) <-chan time.Time
}

type systemClock struct{}

// Now returns the current time in UTC.
func (systemClock) Now() time.Time { return time.Now().UTC() }

// After is time.After.
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Option configures a Runner.
type Option func(*config)

type config struct {
	clock           Clock
	backoff         backoff.Policy
	log             *slog.Logger
	observer        Observer
	concurrency     int
	pollInterval    time.Duration
	leaseGrace      time.Duration
	shutdownTimeout time.Duration
	table           Table
	idFunc          func() string
	err             error
}

func (c *config) fail(name string, v any) {
	if c.err == nil {
		c.err = fmt.Errorf("%w: %s %v", ErrInvalidOption, name, v)
	}
}

// WithClock sets the time source. The default is the system clock. A nil
// clock is ignored.
func WithClock(c Clock) Option {
	return func(cfg *config) {
		if c != nil {
			cfg.clock = c
		}
	}
}

// WithTable sets the name of the jobs table. The default is [DefaultTable].
// The table must have been created with [SchemaFor] (or [Table.Install]) for
// the same name. NewRunner rejects a name that is not a plain SQL identifier.
func WithTable(name string) Option {
	return func(cfg *config) { cfg.table = Table(name) }
}

// WithIDFunc sets the function that makes the id of a new job. The default
// makes "job_" followed by a lowercase ULID, monotonic within the Runner. The
// function must return a unique, non-empty string and be safe for concurrent
// use. A nil function is ignored.
func WithIDFunc(f func() string) Option {
	return func(cfg *config) {
		if f != nil {
			cfg.idFunc = f
		}
	}
}

// WithBackoff sets the retry schedule: after the n-th failed attempt a job is
// due again Policy.Delay(n) later. The default is the zero backoff.Policy
// (one second, doubling, capped at five minutes, no jitter). NewRunner
// rejects an invalid policy.
func WithBackoff(p backoff.Policy) Option {
	return func(cfg *config) {
		if err := p.Validate(); err != nil && cfg.err == nil {
			cfg.err = fmt.Errorf("%w: %w", ErrInvalidOption, err)
		}
		cfg.backoff = p
	}
}

// WithLogger sets the logger for events worth a line: handler failures,
// panics (with the stack), lost leases and database errors. Without it the
// Runner logs nothing.
func WithLogger(l *slog.Logger) Option {
	return func(cfg *config) { cfg.log = l }
}

// WithObserver sets the Observer that receives an Event for every state
// change of a job.
func WithObserver(o Observer) Option {
	return func(cfg *config) { cfg.observer = o }
}

// WithConcurrency sets how many handlers run at once; n must be at least 1.
// The default is DefaultConcurrency.
func WithConcurrency(n int) Option {
	return func(cfg *config) {
		if n < 1 {
			cfg.fail("concurrency", n)
			return
		}
		cfg.concurrency = n
	}
}

// WithPollInterval sets how long Run waits before looking for due jobs when
// nothing wakes it; d must be positive. The default is DefaultPollInterval.
func WithPollInterval(d time.Duration) Option {
	return func(cfg *config) {
		if d <= 0 {
			cfg.fail("poll interval", d)
			return
		}
		cfg.pollInterval = d
	}
}

// WithLeaseGrace sets the time added to a kind's timeout to get the lease of
// a running job; d must be positive. The default is DefaultLeaseGrace.
func WithLeaseGrace(d time.Duration) Option {
	return func(cfg *config) {
		if d <= 0 {
			cfg.fail("lease grace", d)
			return
		}
		cfg.leaseGrace = d
	}
}

// WithShutdownTimeout sets how long running handlers get to finish after
// Run's context ends, before their contexts are canceled; d must not be
// negative (zero cancels them at once). The default is DefaultShutdownTimeout.
func WithShutdownTimeout(d time.Duration) Option {
	return func(cfg *config) {
		if d < 0 {
			cfg.fail("shutdown timeout", d)
			return
		}
		cfg.shutdownTimeout = d
	}
}
