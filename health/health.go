package health

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Status is the overall state of a [Checker], as reported by readiness.
type Status string

// Overall states.
const (
	// StatusStarting means [Checker.MarkReady] has not been called yet.
	StatusStarting Status = "starting"
	// StatusReady means every check passed.
	StatusReady Status = "ready"
	// StatusDegraded means no required check failed, but at least one
	// check reported a degraded result.
	StatusDegraded Status = "degraded"
	// StatusFailed means at least one required check failed.
	StatusFailed Status = "failed"
	// StatusStopping means [Checker.MarkStopping] has been called.
	StatusStopping Status = "stopping"
	// StatusUnknown is reported by [Checker.Snapshot] when the checker is
	// ready but no evaluation has been made yet.
	StatusUnknown Status = "unknown"
)

// CheckStatus is the outcome of one check.
type CheckStatus string

// Check outcomes.
const (
	// CheckOK means the check returned nil.
	CheckOK CheckStatus = "ok"
	// CheckDegraded means an optional check failed, or a check returned an
	// error made with [Degrade].
	CheckDegraded CheckStatus = "degraded"
	// CheckFailed means a required check failed.
	CheckFailed CheckStatus = "failed"
)

// CheckResult is the outcome of one check in a [Report].
type CheckResult struct {
	// Name is the check's name.
	Name string `json:"name"`
	// Status is the outcome.
	Status CheckStatus `json:"status"`
	// Required repeats [Check.Required].
	Required bool `json:"required"`
	// Code is a short public error code ("timeout", "disk_full"), empty
	// when the check passed. See [Error].
	Code string `json:"code,omitempty"`
	// Detail is the error text. It may name paths or hosts, so the public
	// readiness handler leaves it out; see [Checker.Details].
	Detail string `json:"detail,omitempty"`
	// DurationMS is how long the check took, in milliseconds, as measured
	// by the checker's clock.
	DurationMS float64 `json:"duration_ms,omitempty"`
}

// Report is the result of a readiness evaluation and the body of the
// readiness and details handlers.
type Report struct {
	// Status is the overall state.
	Status Status `json:"status"`
	// Checks holds one result per check, in the order the checks were
	// added. It is empty (never nil) while starting or stopping, when the
	// checks are not run.
	Checks []CheckResult `json:"checks"`
	// CheckedAt is when the checks ran, zero when they did not.
	CheckedAt time.Time `json:"checked_at,omitzero"`
}

func (r Report) clone() Report {
	r.Checks = slices.Clone(r.Checks)
	if r.Checks == nil {
		r.Checks = []CheckResult{}
	}
	return r
}

// Checker runs named checks and tracks the process lifecycle (starting,
// serving, stopping). Create one with [New]; the zero value is not usable.
//
// A Checker is safe for concurrent use. Evaluations are serialized: a
// caller that arrives while checks run waits for them and, when caching is
// on, reuses their result.
type Checker struct {
	cfg config

	mu     sync.Mutex // guards checks, gen, life
	checks []*entry
	gen    uint64 // incremented by Add; a cached report is valid for one generation
	life   Status

	evalSem chan struct{} // capacity 1: serializes evaluations; guards entry.prev
	last    atomic.Pointer[snapshot]
}

type entry struct {
	Check

	// Guarded by Checker.evalSem.
	inflight chan struct{} // closed when the last run's Func returns
	prev     CheckStatus   // last outcome, for logging transitions
}

type snapshot struct {
	report Report
	at     time.Time
	gen    uint64
}

// New returns a Checker in the starting state, with no checks. Options
// change the defaults: results cached for [DefaultCacheTTL], checks
// bounded by [DefaultTimeout], degraded readiness answered with HTTP 200,
// details hidden from the public readiness handler, the system clock in
// UTC, and no logging.
func New(opts ...Option) *Checker {
	cfg := config{
		cacheTTL:       DefaultCacheTTL,
		timeout:        DefaultTimeout,
		degradedStatus: 200,
		clock:          systemClock{},
	}
	for _, o := range opts {
		o(&cfg)
	}
	return &Checker{cfg: cfg, life: StatusStarting, evalSem: make(chan struct{}, 1)}
}

// MarkReady records that startup has finished: readiness now follows the
// checks. It does nothing after [Checker.MarkStopping].
func (c *Checker) MarkReady() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.life == StatusStarting {
		c.life = StatusReady
	}
}

// MarkStopping records that graceful shutdown has begun. From then on
// readiness reports [StatusStopping] (HTTP 503) without running checks, so
// load balancers stop sending traffic while in-flight requests drain.
// Liveness is not affected. Stopping is final.
func (c *Checker) MarkStopping() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.life = StatusStopping
}

func (c *Checker) lifecycle() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.life
}

func lifecycleReport(s Status) Report {
	return Report{Status: s, Checks: []CheckResult{}}
}

// Evaluate returns the current readiness report. While starting or
// stopping it returns that state without running checks. Otherwise it
// reuses the last evaluation when it is younger than the cache TTL (by the
// checker's clock; a clock that never advances never expires it) and no
// check was added since, and runs every check concurrently, each bounded
// by its timeout, when it is not.
//
// A result whose ctx ended during the run is returned but neither cached
// nor logged, so a client that disconnects cannot leave a failed report
// behind. Evaluations are serialized; a caller waiting for the running one
// stops waiting when its own ctx ends and gets the last cached report.
func (c *Checker) Evaluate(ctx context.Context) Report {
	return c.evaluate(ctx, false)
}

// Refresh is [Checker.Evaluate] without the cache: it runs the checks now
// (unless starting or stopping) and caches the result.
func (c *Checker) Refresh(ctx context.Context) Report {
	return c.evaluate(ctx, true)
}

func (c *Checker) evaluate(ctx context.Context, force bool) Report {
	if life := c.lifecycle(); life != StatusReady {
		return lifecycleReport(life)
	}
	select {
	case c.evalSem <- struct{}{}: // uncontended: take it even when ctx has ended
		defer func() { <-c.evalSem }()
	default:
		select {
		case c.evalSem <- struct{}{}:
			defer func() { <-c.evalSem }()
		case <-ctx.Done():
			// Gave up waiting for the running evaluation: answer with the last
			// cached report instead of queueing behind a slow check.
			return c.Snapshot()
		}
	}

	c.mu.Lock()
	entries := slices.Clone(c.checks)
	gen := c.gen
	c.mu.Unlock()

	if s := c.last.Load(); !force && c.fresh(s, gen) {
		return s.report.clone()
	}
	rep := c.run(ctx, entries)
	if ctx.Err() == nil {
		c.last.Store(&snapshot{report: rep, at: c.cfg.clock.Now(), gen: gen})
	}
	if life := c.lifecycle(); life != StatusReady {
		return lifecycleReport(life)
	}
	return rep.clone()
}

func (c *Checker) fresh(s *snapshot, gen uint64) bool {
	if s == nil || s.gen != gen || c.cfg.cacheTTL <= 0 {
		return false
	}
	age := c.cfg.clock.Now().Sub(s.at)
	return age >= 0 && age < c.cfg.cacheTTL
}

// Snapshot returns the last cached evaluation without running checks, for
// metrics collectors and status pages. While starting or stopping it
// returns that state; when no evaluation has been cached yet it returns
// [StatusUnknown]. It never blocks on running checks. Use [Checker.Run] to
// keep it current when nobody polls readiness.
func (c *Checker) Snapshot() Report {
	if life := c.lifecycle(); life != StatusReady {
		return lifecycleReport(life)
	}
	s := c.last.Load()
	if s == nil {
		return lifecycleReport(StatusUnknown)
	}
	return s.report.clone()
}

// Run refreshes the readiness report every interval until ctx ends, so
// [Checker.Snapshot] and logged transitions stay current. It skips the
// checks while starting or stopping. An interval of zero or less uses
// [DefaultInterval]. Run blocks; start it in its own goroutine.
func (c *Checker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	for {
		if c.lifecycle() == StatusReady {
			c.Refresh(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-c.cfg.clock.After(interval):
		}
	}
}

func (c *Checker) run(ctx context.Context, entries []*entry) Report {
	start := c.cfg.clock.Now()
	results := make([]CheckResult, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Go(func() { results[i] = c.runOne(ctx, e) })
	}
	wg.Wait()

	status := StatusReady
	for i := range results {
		switch results[i].Status {
		case CheckFailed:
			status = StatusFailed
		case CheckDegraded:
			if status == StatusReady {
				status = StatusDegraded
			}
		default:
		}
	}
	// A canceled evaluation (client gone, shutdown) says nothing about the
	// checks: its failures are neither logged nor remembered as transitions.
	if ctx.Err() == nil {
		for i, e := range entries {
			c.logTransition(ctx, e, &results[i])
		}
	}
	return Report{Status: status, Checks: results, CheckedAt: start}
}

func (c *Checker) logTransition(ctx context.Context, e *entry, r *CheckResult) {
	prev := e.prev
	e.prev = r.Status
	log := c.cfg.logger
	if log == nil || prev == r.Status || (prev == "" && r.Status == CheckOK) {
		return
	}
	if r.Status == CheckOK {
		log.LogAttrs(ctx, slog.LevelInfo, "health check recovered",
			slog.String("check", r.Name))
		return
	}
	log.LogAttrs(ctx, slog.LevelWarn, "health check "+string(r.Status),
		slog.String("check", r.Name),
		slog.Bool("required", r.Required),
		slog.String("code", r.Code),
		slog.String("error", r.Detail))
}
