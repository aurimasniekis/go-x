package deadline_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/deadline"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// spy is a fake clock that reports the duration of every timer the loop
// sets, which also tells a test that a round has ended.
type spy struct {
	*clock.Fake

	afters chan time.Duration
}

func newSpy() *spy {
	return &spy{Fake: clock.NewFake(epoch), afters: make(chan time.Duration, 64)}
}

func (s *spy) After(d time.Duration) <-chan time.Time {
	ch := s.Fake.After(d)

	// Never block: a loop that spins on zero waits must still reach its
	// cancellation check.
	select {
	case s.afters <- d:
	default:
	}

	return ch
}

// wait returns the duration of the next timer the loop sets.
func (s *spy) wait() time.Duration { return <-s.afters }

// run starts l.Run in a goroutine. stop cancels it and returns its error.
type running struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func run(t *testing.T, l *deadline.Loop, tasks ...deadline.Task) *running {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	r := &running{cancel: cancel, done: make(chan struct{})}

	go func() {
		defer close(r.done)

		r.err = l.Run(ctx, tasks...)
	}()

	t.Cleanup(func() {
		cancel()
		<-r.done
	})

	return r
}

func (r *running) stop() error {
	r.cancel()
	<-r.done

	return r.err
}

// at returns a Next function that always reports clk.Now()+d.
func at(clk clock.Clock, d time.Duration) func(context.Context) (time.Time, error) {
	return func(context.Context) (time.Time, error) { return clk.Now().Add(d), nil }
}

func TestLoopFirstRoundAtOnceThenEarliestDeadlineWins(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		idle     time.Duration
		tasks    func(clk clock.Clock) []deadline.Task
		wantWait time.Duration
	}{
		{
			name: "earliest of several",
			tasks: func(clk clock.Clock) []deadline.Task {
				return []deadline.Task{
					{Name: "slow", Next: at(clk, 10*time.Minute), Due: func(context.Context) (int, error) { return 0, nil }},
					{Name: "fast", Next: at(clk, 5*time.Minute), Due: func(context.Context) (int, error) { return 0, nil }},
					{Name: "later", Next: at(clk, 7*time.Minute), Due: func(context.Context) (int, error) { return 0, nil }},
				}
			},
			wantWait: 5 * time.Minute,
		},
		{
			name: "zero times and missing Next are ignored",
			tasks: func(clk clock.Clock) []deadline.Task {
				return []deadline.Task{
					{Name: "none", Next: func(context.Context) (time.Time, error) { return time.Time{}, nil }, Due: func(context.Context) (int, error) { return 0, nil }},
					{Name: "nonext", Due: func(context.Context) (int, error) { return 0, nil }},
					{Name: "one", Next: at(clk, 3*time.Minute), Due: func(context.Context) (int, error) { return 0, nil }},
				}
			},
			wantWait: 3 * time.Minute,
		},
		{
			name: "nothing scheduled waits the default idle time",
			tasks: func(clock.Clock) []deadline.Task {
				return []deadline.Task{{Name: "idle", Due: func(context.Context) (int, error) { return 0, nil }}}
			},
			wantWait: deadline.DefaultIdleWait,
		},
		{
			name: "no tasks at all waits the idle time",
			tasks: func(clock.Clock) []deadline.Task {
				return nil
			},
			idle:     30 * time.Minute,
			wantWait: 30 * time.Minute,
		},
		{
			name: "far deadline is capped by IdleWait",
			idle: time.Minute,
			tasks: func(clk clock.Clock) []deadline.Task {
				return []deadline.Task{{Name: "far", Next: at(clk, 24*time.Hour), Due: func(context.Context) (int, error) { return 0, nil }}}
			},
			wantWait: time.Minute,
		},
		{
			name: "deadline in the past waits zero",
			tasks: func(clk clock.Clock) []deadline.Task {
				return []deadline.Task{{Name: "late", Next: at(clk, -time.Hour), Due: func(context.Context) (int, error) { return 0, nil }}}
			},
			wantWait: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clk := newSpy()
			l := &deadline.Loop{Clock: clk, IdleWait: tt.idle}
			r := run(t, l, tt.tasks(clk)...)

			if got := clk.wait(); got != 0 {
				t.Fatalf("first timer = %v, want 0 (first round runs at once)", got)
			}

			if got := clk.wait(); got != tt.wantWait {
				t.Fatalf("wait after first round = %v, want %v", got, tt.wantWait)
			}

			if err := r.stop(); !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want context.Canceled", err)
			}
		})
	}
}

func TestLoopRunsDueWhenDeadlineArrives(t *testing.T) {
	t.Parallel()

	clk := newSpy()
	next := epoch.Add(time.Hour)

	var ran atomic.Int32

	task := deadline.Task{
		Name: "expire",
		Next: func(context.Context) (time.Time, error) { return next, nil },
		Due: func(context.Context) (int, error) {
			if ran.Add(1) > 1 {
				next = time.Time{} // only the loop goroutine touches next
			}

			return 1, nil
		},
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, task)

	clk.wait() // initial
	if got := clk.wait(); got != time.Hour {
		t.Fatalf("wait = %v, want 1h", got)
	}

	clk.Advance(time.Hour)

	if got := clk.wait(); got != deadline.DefaultIdleWait {
		t.Fatalf("wait after the deadline round = %v, want the idle wait", got)
	}

	if n := ran.Load(); n != 2 {
		t.Fatalf("Due ran %d times, want 2", n)
	}

	_ = r.stop()
}

func TestLoopKickReplans(t *testing.T) {
	t.Parallel()

	clk := newSpy()

	var target atomic.Int64 // minutes from epoch

	target.Store(10)

	var rounds atomic.Int32

	task := deadline.Task{
		Name: "a",
		Next: func(context.Context) (time.Time, error) {
			return epoch.Add(time.Duration(target.Load()) * time.Minute), nil
		},
		Due: func(context.Context) (int, error) { rounds.Add(1); return 0, nil },
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, task)

	clk.wait()

	if got := clk.wait(); got != 10*time.Minute {
		t.Fatalf("wait = %v, want 10m", got)
	}

	target.Store(1)
	l.Kick() // no clock movement: only the kick can start this round

	if got := clk.wait(); got != time.Minute {
		t.Fatalf("wait after kick = %v, want 1m", got)
	}

	if n := rounds.Load(); n != 2 {
		t.Fatalf("rounds = %d, want 2", n)
	}

	_ = r.stop()
}

func TestLoopKickBeforeRunIsAbsorbedByFirstRound(t *testing.T) {
	t.Parallel()

	clk := newSpy()
	l := &deadline.Loop{Clock: clk}
	l.Kick()
	l.Kick()

	var rounds atomic.Int32

	r := run(t, l, deadline.Task{Name: "a", Due: func(context.Context) (int, error) { rounds.Add(1); return 0, nil }})

	clk.wait() // initial timer
	clk.wait() // end of the first round

	if n := rounds.Load(); n != 1 {
		t.Fatalf("rounds = %d, want 1 (the first round absorbs earlier kicks)", n)
	}

	_ = r.stop()
}

func TestLoopBacksOffAfterFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		policy   backoff.Policy
		idle     time.Duration
		failures int
		want     []time.Duration // waits after each failed round
		wantIdle time.Duration   // wait after the first good round
	}{
		{
			name:     "default policy doubles from one second",
			failures: 4,
			want:     []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second},
			wantIdle: deadline.DefaultIdleWait,
		},
		{
			name:     "default policy caps at one minute",
			failures: 8,
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
				time.Minute, time.Minute,
			},
			wantIdle: deadline.DefaultIdleWait,
		},
		{
			name:     "custom policy",
			policy:   backoff.Policy{Base: 100 * time.Millisecond, Max: 250 * time.Millisecond, Factor: 2},
			failures: 3,
			want:     []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond},
			wantIdle: deadline.DefaultIdleWait,
		},
		{
			name:     "max alone shrinks the base",
			policy:   backoff.Policy{Max: 500 * time.Millisecond},
			failures: 2,
			want:     []time.Duration{500 * time.Millisecond, 500 * time.Millisecond},
			wantIdle: deadline.DefaultIdleWait,
		},
		{
			name:     "idle wait caps the backoff",
			idle:     3 * time.Second,
			failures: 3,
			want:     []time.Duration{time.Second, 2 * time.Second, 3 * time.Second},
			wantIdle: 3 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clk := newSpy()
			l := &deadline.Loop{Clock: clk, Policy: tt.policy, IdleWait: tt.idle}

			var calls atomic.Int32

			task := deadline.Task{
				Name: "flaky",
				Due: func(context.Context) (int, error) {
					if int(calls.Add(1)) <= tt.failures {
						return 0, errors.New("boom")
					}

					return 0, nil
				},
			}
			r := run(t, l, task)

			clk.wait() // initial

			for i, want := range tt.want {
				got := clk.wait()
				if got != want {
					t.Fatalf("wait after failure %d = %v, want %v", i+1, got, want)
				}

				clk.Advance(got)
			}

			if got := clk.wait(); got != tt.wantIdle {
				t.Fatalf("wait after recovery = %v, want %v", got, tt.wantIdle)
			}

			_ = r.stop()
		})
	}
}

func TestLoopBackoffResetsAfterSuccess(t *testing.T) {
	t.Parallel()

	clk := newSpy()

	var calls atomic.Int32

	// Fails on calls 1, 2 and 4.
	task := deadline.Task{
		Name: "flaky",
		Due: func(context.Context) (int, error) {
			if n := calls.Add(1); n <= 2 || n == 4 {
				return 0, errors.New("boom")
			}

			return 0, nil
		},
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, task)

	clk.wait()

	for _, want := range []time.Duration{time.Second, 2 * time.Second, deadline.DefaultIdleWait} {
		got := clk.wait()
		if got != want {
			t.Fatalf("wait = %v, want %v", got, want)
		}

		clk.Advance(got)
	}

	// Call 3 succeeded and reset the count: call 4 fails with the first delay.
	if got := clk.wait(); got != time.Second {
		t.Fatalf("wait after a failure that follows a success = %v, want 1s", got)
	}

	_ = r.stop()
}

func TestLoopKickDuringBackoffRunsAtOnce(t *testing.T) {
	t.Parallel()

	clk := newSpy()

	var calls atomic.Int32

	task := deadline.Task{
		Name: "flaky",
		Due: func(context.Context) (int, error) {
			if calls.Add(1) <= 2 {
				return 0, errors.New("boom")
			}

			return 0, nil
		},
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, task)

	clk.wait()

	if got := clk.wait(); got != time.Second {
		t.Fatalf("wait = %v, want 1s", got)
	}

	l.Kick() // the clock does not move

	if got := clk.wait(); got != 2*time.Second {
		t.Fatalf("wait after kick = %v, want 2s (second consecutive failure)", got)
	}

	_ = r.stop()
}

func TestLoopNextErrorBacksOff(t *testing.T) {
	t.Parallel()

	clk := newSpy()

	var calls atomic.Int32

	task := deadline.Task{
		Name: "db",
		Next: func(context.Context) (time.Time, error) {
			if calls.Add(1) == 1 {
				return time.Time{}, errors.New("db down")
			}

			return epoch.Add(time.Minute), nil
		},
		Due: func(context.Context) (int, error) { return 0, nil },
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, task)

	clk.wait()

	got := clk.wait()
	if got != time.Second {
		t.Fatalf("wait after Next error = %v, want 1s", got)
	}

	clk.Advance(got)

	if got := clk.wait(); got != time.Minute-time.Second {
		t.Fatalf("wait after recovery = %v, want 59s", got)
	}

	_ = r.stop()
}

func TestLoopFailedTaskDoesNotStarveOthers(t *testing.T) {
	t.Parallel()

	clk := newSpy()

	var good atomic.Int32

	tasks := []deadline.Task{
		{Name: "bad", Due: func(context.Context) (int, error) { return 0, errors.New("boom") }},
		{Name: "good", Due: func(context.Context) (int, error) { good.Add(1); return 1, nil }},
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, tasks...)

	clk.wait()
	clk.wait()

	if good.Load() != 1 {
		t.Fatalf("good task ran %d times, want 1", good.Load())
	}

	_ = r.stop()
}

func TestLoopFailedTaskDoesNotDelayOthersDeadline(t *testing.T) {
	t.Parallel()

	clk := newSpy()
	tasks := []deadline.Task{
		{Name: "bad", Due: func(context.Context) (int, error) { return 0, errors.New("boom") }},
		{Name: "b", Next: func(context.Context) (time.Time, error) { return epoch.Add(5 * time.Second), nil }, Due: func(context.Context) (int, error) { return 0, nil }},
	}
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, tasks...)

	clk.wait()

	// Backoff would be 1s, 2s, 4s; b is due at +5s, so the third wait is
	// shortened to the 2s that remain.
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 2 * time.Second} {
		got := clk.wait()
		if got != want {
			t.Fatalf("wait %d = %v, want %v", i+1, got, want)
		}

		clk.Advance(got)
	}

	_ = r.stop()
}

func TestLoopCancelDuringRoundStopsRound(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		next bool
	}{{"Due", false}, {"Next", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var laterDue, laterNext atomic.Int32

			started := make(chan struct{})
			first := deadline.Task{
				Name: "first",
				Due: func(ctx context.Context) (int, error) {
					if !tt.next {
						close(started)
						<-ctx.Done()
					}

					return 0, nil
				},
			}

			if tt.next {
				first.Next = func(ctx context.Context) (time.Time, error) {
					close(started)
					<-ctx.Done()

					return time.Time{}, ctx.Err()
				}
			}

			second := deadline.Task{
				Name: "second",
				Next: func(context.Context) (time.Time, error) { laterNext.Add(1); return time.Time{}, nil },
				Due:  func(context.Context) (int, error) { laterDue.Add(1); return 0, nil },
			}

			clk := newSpy()
			r := run(t, &deadline.Loop{Clock: clk}, first, second)

			<-started

			err := r.stop()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run error = %v, want context.Canceled", err)
			}

			wantDue := int32(0)
			if tt.next {
				wantDue = 1 // all Due functions ran before the Next phase
			}

			if got := laterDue.Load(); got != wantDue {
				t.Fatalf("second Due ran %d times, want %d", got, wantDue)
			}

			if got := laterNext.Load(); got != 0 {
				t.Fatalf("second Next ran %d times after cancel, want 0", got)
			}
		})
	}
}

func TestLoopRecoversPanics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		task func(calls *atomic.Int32) deadline.Task
	}{
		{
			name: "in Due",
			task: func(calls *atomic.Int32) deadline.Task {
				return deadline.Task{Name: "p", Due: func(context.Context) (int, error) {
					if calls.Add(1) == 1 {
						panic("kaboom")
					}

					return 0, nil
				}}
			},
		},
		{
			name: "in Next",
			task: func(calls *atomic.Int32) deadline.Task {
				return deadline.Task{
					Name: "p",
					Due:  func(context.Context) (int, error) { return 0, nil },
					Next: func(context.Context) (time.Time, error) {
						if calls.Add(1) == 1 {
							panic("kaboom")
						}

						return time.Time{}, nil
					},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var (
				logs  bytes.Buffer
				calls atomic.Int32
			)

			clk := newSpy()
			l := &deadline.Loop{Clock: clk, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
			r := run(t, l, tt.task(&calls))

			clk.wait()

			got := clk.wait()
			if got != time.Second {
				t.Fatalf("wait after panic = %v, want 1s backoff", got)
			}

			clk.Advance(got)

			if got := clk.wait(); got != deadline.DefaultIdleWait {
				t.Fatalf("wait after recovery = %v, want idle wait", got)
			}

			if err := r.stop(); !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want context.Canceled", err)
			}

			out := logs.String()
			if !strings.Contains(out, deadline.ErrPanic.Error()) || !strings.Contains(out, "kaboom") || !strings.Contains(out, "task=p") {
				t.Fatalf("log does not describe the panic: %s", out)
			}
		})
	}
}

func TestLoopCancelWhileWaiting(t *testing.T) {
	t.Parallel()

	clk := newSpy()
	l := &deadline.Loop{Clock: clk}
	r := run(t, l, deadline.Task{Name: "a", Next: at(clk, time.Hour), Due: func(context.Context) (int, error) { return 0, nil }})

	clk.wait()
	clk.wait()

	// The clock never moves, so only cancellation can end the wait.
	err := r.stop()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}

func TestLoopCancelDuringDueIsNotAFailure(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	started := make(chan struct{})
	l := &deadline.Loop{Clock: newSpy(), Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	r := run(t, l, deadline.Task{Name: "slow", Due: func(ctx context.Context) (int, error) {
		close(started)
		<-ctx.Done()

		return 0, ctx.Err()
	}})

	<-started

	if err := r.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}

	if logs.Len() != 0 {
		t.Fatalf("cancellation was logged as a failure: %s", logs.String())
	}
}

func TestLoopLogsWork(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	clk := newSpy()
	l := &deadline.Loop{Clock: clk, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	r := run(t, l, deadline.Task{Name: "sweep", Due: func(context.Context) (int, error) { return 3, nil }})

	clk.wait()
	clk.wait()
	_ = r.stop()

	out := logs.String()
	if !strings.Contains(out, "task=sweep") || !strings.Contains(out, "count=3") {
		t.Fatalf("log = %q, want the task name and count", out)
	}
}

func TestLoopRunErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		loop  *deadline.Loop
		tasks []deadline.Task
		want  error
	}{
		{
			name:  "task without Due",
			loop:  &deadline.Loop{Clock: newSpy()},
			tasks: []deadline.Task{{Name: "broken"}},
			want:  deadline.ErrInvalidTask,
		},
		{
			name:  "invalid policy",
			loop:  &deadline.Loop{Clock: newSpy(), Policy: backoff.Policy{Jitter: 2}},
			tasks: nil,
			want:  backoff.ErrInvalidPolicy,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.loop.Run(t.Context(), tt.tasks...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Run = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestLoopRejectsSecondRun(t *testing.T) {
	t.Parallel()

	clk := newSpy()
	l := &deadline.Loop{Clock: clk}
	r := run(t, l)

	clk.wait()
	clk.wait() // the first Run is active

	if err := l.Run(t.Context()); !errors.Is(err, deadline.ErrRunning) {
		t.Fatalf("second Run = %v, want ErrRunning", err)
	}

	_ = r.stop()

	// A stopped loop can run again.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := l.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after stop = %v, want context.Canceled", err)
	}
}

func TestLoopZeroValueUsesSystemClock(t *testing.T) {
	t.Parallel()

	ran := make(chan struct{}, 1)

	var l deadline.Loop

	r := run(t, &l, deadline.Task{Name: "a", Due: func(context.Context) (int, error) {
		select {
		case ran <- struct{}{}:
		default:
		}

		return 0, nil
	}})

	<-ran // the first round runs at once

	if err := r.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}
