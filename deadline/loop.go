package deadline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
)

// Defaults used for the zero fields of a [Loop].
const (
	// DefaultIdleWait is the longest the loop sleeps when [Loop.IdleWait] is
	// zero, whether nothing is scheduled or the earliest deadline is further
	// away.
	DefaultIdleWait = time.Hour
	// DefaultRetryBase is the wait after the first failed round when the
	// [Loop.Policy] has no Base.
	DefaultRetryBase = time.Second
	// DefaultRetryMax caps the wait after failed rounds when the
	// [Loop.Policy] has no Max.
	DefaultRetryMax = time.Minute
)

var (
	// ErrInvalidTask is returned (wrapped) by [Loop.Run] for a task without
	// a Due function.
	ErrInvalidTask = errors.New("deadline: invalid task")
	// ErrRunning is returned by [Loop.Run] when another Run of the same loop
	// is still active.
	ErrRunning = errors.New("deadline: loop is already running")
	// ErrPanic marks the error made from a panic in a task's Next or Due
	// function. It is wrapped in the error logged for the failed round.
	ErrPanic = errors.New("deadline: task panicked")
)

// Task is one named deadline driven by a [Loop].
//
// Both functions may run on every round, always from the goroutine that
// called [Loop.Run], one after another. A panic in either is recovered and
// counts as a failure of the round.
type Task struct {
	// Name identifies the task in logs. It need not be unique.
	Name string
	// Next returns the earliest time at which the task has work to do, or
	// the zero time when it has none. It may be nil, meaning the task is
	// only run when something else wakes the loop. Next must move forward
	// once Due has done its work: a time that stays in the past makes the
	// loop run without waiting.
	Next func(ctx context.Context) (time.Time, error)
	// Due does the work that is due now and returns how many items it
	// handled; the count is only logged. It is required.
	Due func(ctx context.Context) (int, error)
}

// Loop runs [Task]s from one timer set to the earliest of their deadlines,
// so nothing polls. [Loop.Kick] wakes it early, for example after a commit
// that may have moved a deadline, and a round in which a task failed is
// retried after a backoff instead of at the next deadline.
//
// A round runs every task's Due, in the order given, then asks every Next
// for the following wake-up. The first round runs at once, so work left over
// from before a restart is picked up on start. After a round in which a Due
// or Next function failed, the wait comes from the [backoff.Policy] alone,
// growing with each consecutive failed round, because the failing task's
// deadline is usually still due and waiting for it would spin. A kick still
// ends the wait. Errors that arrive after the context ended are not failures.
//
// The zero Loop is ready to use: it runs on the system clock, retries after
// DefaultRetryBase doubling up to DefaultRetryMax, sleeps at most
// DefaultIdleWait and logs nothing. Set the fields before the first Run and
// do not change them while a Run is active or afterwards. Kick is safe for concurrent use at any time;
// only one Run may be active per Loop. A Loop must not be copied after first
// use.
type Loop struct {
	// Clock supplies the time and the timer. Nil means [clock.System].
	Clock clock.Clock
	// Policy sets the wait after consecutive failed rounds. Zero fields mean
	// DefaultRetryBase and DefaultRetryMax with the backoff module's default
	// factor and no jitter. Run rejects an invalid policy.
	Policy backoff.Policy
	// IdleWait bounds every wait. Zero (or negative) means DefaultIdleWait.
	IdleWait time.Duration
	// Logger receives one line per failed task and per round that handled
	// work. Nil logs nothing.
	Logger *slog.Logger

	kicker  Kicker
	running atomic.Bool
}

// Kick asks the loop to run a round now, or as soon as the current one
// ends. Kicks made while a round runs or before Run starts coalesce into one
// extra round. It never blocks and is safe for concurrent use.
func (l *Loop) Kick() { l.kicker.Kick() }

// Run drives tasks until ctx ends. It returns an error wrapping ctx.Err()
// then, promptly, without waiting for the timer; a task that is running when
// ctx ends is expected to honor ctx itself. Run returns an error
// wrapping [ErrInvalidTask] before doing anything if a task has no Due, an
// error wrapping [backoff.ErrInvalidPolicy] for an invalid Policy, and
// [ErrRunning] if the loop is already running. Task failures never end Run.
func (l *Loop) Run(ctx context.Context, tasks ...Task) error {
	for i, t := range tasks {
		if t.Due == nil {
			return fmt.Errorf("%w: task %d (%q) has no Due function", ErrInvalidTask, i, t.Name)
		}
	}

	policy := l.policy()
	if err := policy.Validate(); err != nil {
		return fmt.Errorf("deadline: %w", err)
	}

	if !l.running.CompareAndSwap(false, true) {
		return ErrRunning
	}
	defer l.running.Store(false)

	clk := l.Clock
	if clk == nil {
		clk = clock.System()
	}

	idle := l.IdleWait
	if idle <= 0 {
		idle = DefaultIdleWait
	}

	log := l.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	r := runner{tasks: tasks, log: log}
	timer := clk.After(0)
	failures := 0

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("deadline: loop stopped: %w", ctx.Err())
		case <-l.kicker.C():
		case <-timer:
		}

		if ctx.Err() != nil {
			return fmt.Errorf("deadline: loop stopped: %w", ctx.Err())
		}

		var wait time.Duration

		next, failed := r.round(ctx, clk)
		switch {
		case failed:
			failures++
			wait = min(policy.Delay(failures, nil), idle)
		case next.IsZero():
			failures = 0
			wait = idle
		default:
			failures = 0
			wait = min(max(next.Sub(clk.Now()), 0), idle)
		}

		timer = clk.After(wait)
	}
}

// policy returns l.Policy with the loop's defaults for a zero Base and Max.
func (l *Loop) policy() backoff.Policy {
	p := l.Policy
	if p.Max == 0 {
		p.Max = max(DefaultRetryMax, p.Base)
	}

	if p.Base == 0 {
		p.Base = min(DefaultRetryBase, p.Max)
	}

	return p
}

type runner struct {
	tasks []Task
	log   *slog.Logger
}

// round runs every Due and, when all succeeded, every Next. It reports the
// earliest next time (zero for none) and whether anything failed.
func (r *runner) round(ctx context.Context, _ clock.Clock) (next time.Time, failed bool) {
	for _, t := range r.tasks {
		n, err := callDue(ctx, t)
		switch {
		case err != nil && ctx.Err() == nil:
			failed = true

			r.log.Warn("deadline task failed", slog.String("task", t.Name), slog.Any("error", err))
		case n > 0:
			r.log.Info("deadline task done", slog.String("task", t.Name), slog.Int("count", n))
		}
	}

	if failed {
		return time.Time{}, true
	}

	for _, t := range r.tasks {
		if t.Next == nil {
			continue
		}

		at, err := callNext(ctx, t)
		if err != nil {
			if ctx.Err() == nil {
				failed = true

				r.log.Warn("deadline next failed", slog.String("task", t.Name), slog.Any("error", err))
			}

			continue
		}

		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}

	return next, failed
}

func callDue(ctx context.Context, t Task) (n int, err error) {
	defer recoverPanic(t.Name, &err)

	return t.Due(ctx)
}

func callNext(ctx context.Context, t Task) (at time.Time, err error) {
	defer recoverPanic(t.Name, &err)

	return t.Next(ctx)
}

func recoverPanic(name string, err *error) {
	if v := recover(); v != nil {
		*err = fmt.Errorf("%w: %q: %v\n%s", ErrPanic, name, v, debug.Stack())
	}
}
