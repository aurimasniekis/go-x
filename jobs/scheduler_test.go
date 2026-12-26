package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/jobs"
)

func newScheduler(t *testing.T, c *fakeClock, tasks ...jobs.Task) *jobs.Scheduler {
	t.Helper()
	s, err := jobs.NewScheduler(tasks, jobs.WithSchedulerClock(c))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// runScheduler starts Run, waits for the first timer of each of the n tasks
// and returns the cancel function and Run's result.
func runScheduler(t *testing.T, c *fakeClock, s *jobs.Scheduler, n int) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	c.AwaitTimers(t, n)
	return cancel, done
}

func stopScheduler(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	cancel()
	if err := recv(t, done); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestSchedulerStartDuringRunIsRefused(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	began := make(chan struct{}, 8)
	release := make(chan struct{})
	s := newScheduler(t, c, jobs.Task{Name: "a", Every: time.Minute, Run: func(context.Context) error {
		began <- struct{}{}
		<-release
		return nil
	}})
	cancel, done := runScheduler(t, c, s, 1)

	// Started by hand.
	if err := s.Start("a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Start("a"); !errors.Is(err, jobs.ErrRunning) {
		t.Errorf("Start right after Start = %v", err)
	}
	recv(t, began)
	if err := s.Start("a"); !errors.Is(err, jobs.ErrRunning) {
		t.Errorf("Start during a run = %v", err)
	}
	if st := s.Status()[0]; !st.Running || !st.NextRun.IsZero() || st.Runs != 0 {
		t.Errorf("status during run = %+v", st)
	}
	// The interval passing during the run does not start a second one.
	c.Advance(time.Hour)
	release <- struct{}{}
	c.AwaitTimers(t, 1)

	// Scheduled.
	c.Advance(time.Minute)
	recv(t, began)
	if err := s.Start("a"); !errors.Is(err, jobs.ErrRunning) {
		t.Errorf("Start during a scheduled run = %v", err)
	}
	release <- struct{}{}
	c.AwaitTimers(t, 1)
	stopScheduler(t, cancel, done)
	if st := s.Status()[0]; st.Runs != 2 || st.Running || len(began) != 0 {
		t.Errorf("status = %+v, extra runs %d", st, len(began))
	}
}

func TestSchedulerPanicCountsAsFailureAndRunsAgain(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	var logs strings.Builder
	var n int
	began := make(chan struct{}, 8)
	s, err := jobs.NewScheduler([]jobs.Task{{Name: "a", Every: time.Minute, Run: func(context.Context) error {
		n++
		began <- struct{}{}
		switch n {
		case 1:
			panic("kaboom")
		case 2:
			return errors.New("plain failure")
		}
		return nil
	}}}, jobs.WithSchedulerClock(c), jobs.WithSchedulerLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	cancel, done := runScheduler(t, c, s, 1)
	wantErrors := []string{"jobs: panic: kaboom", "plain failure", ""}
	wantFailures := []int{1, 2, 2}
	for i := range wantErrors {
		c.Advance(time.Minute)
		recv(t, began)
		c.AwaitTimers(t, 1)
		st := s.Status()[0]
		if st.Runs != i+1 || st.Failures != wantFailures[i] || st.LastError != wantErrors[i] {
			t.Errorf("after run %d: %+v", i+1, st)
		}
	}
	stopScheduler(t, cancel, done)
	if !strings.Contains(logs.String(), "task panicked") || !strings.Contains(logs.String(), "task failed") {
		t.Errorf("logs = %s", logs.String())
	}
}

func TestSchedulerShutdownWaitsForRunningTask(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	began := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool
	s := newScheduler(t, c,
		jobs.Task{Name: "slow", Every: time.Minute, Run: func(ctx context.Context) error {
			close(began)
			<-ctx.Done()
			close(canceled)
			<-release
			finished.Store(true)
			return nil
		}},
		jobs.Task{Name: "idle", Every: time.Hour, Run: func(context.Context) error { return nil }},
	)
	cancel, done := runScheduler(t, c, s, 2)
	if err := s.Start("slow"); err != nil {
		t.Fatal(err)
	}
	recv(t, began)
	cancel()
	recv(t, canceled)
	for _, name := range []string{"slow", "idle"} {
		if err := s.Start(name); !errors.Is(err, jobs.ErrNotRunning) {
			t.Errorf("Start(%s) during shutdown = %v", name, err)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned %v while a task was running", err)
	default:
	}
	close(release)
	if err := recv(t, done); err != nil {
		t.Fatal(err)
	}
	if !finished.Load() {
		t.Error("Run returned before the task finished")
	}
}

func TestSchedulerStatusAndSchedule(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	began := make(chan struct{}, 8)
	s := newScheduler(t, c, jobs.Task{Name: "a", Description: "does a", Every: time.Minute, Run: func(context.Context) error {
		c.Advance(time.Second)
		began <- struct{}{}
		return nil
	}})
	want := jobs.TaskStatus{Name: "a", Description: "does a", Every: time.Minute}
	check := func(when string) {
		t.Helper()
		if got := s.Status(); len(got) != 1 || got[0] != want {
			t.Errorf("%s: status = %+v, want %+v", when, got, want)
		}
	}
	check("before Run")

	cancel, done := runScheduler(t, c, s, 1)
	want.NextRun = start.Add(time.Minute)
	check("running")

	c.Advance(time.Minute)
	recv(t, began)
	c.AwaitTimers(t, 1)
	want.LastRun = start.Add(time.Minute)
	want.Duration = time.Second
	want.Runs = 1
	want.NextRun = start.Add(2*time.Minute + time.Second)
	check("after a scheduled run")

	// A run by hand moves the next scheduled one. The abandoned timer stays
	// pending in the fake clock.
	c.Advance(10 * time.Second)
	if err := s.Start("a"); err != nil {
		t.Fatal(err)
	}
	recv(t, began)
	c.AwaitTimers(t, 2)
	want.LastRun = start.Add(time.Minute + 11*time.Second)
	want.Runs = 2
	want.NextRun = start.Add(2*time.Minute + 12*time.Second)
	check("after Start")

	stopScheduler(t, cancel, done)
	want.NextRun = time.Time{}
	check("after shutdown")
}

func TestSchedulerStartAndRunOutsideRun(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	s := newScheduler(t, c, jobs.Task{Name: "a", Every: time.Minute, Run: func(context.Context) error { return nil }})
	check := func(when string) {
		t.Helper()
		if err := s.Start("a"); !errors.Is(err, jobs.ErrNotRunning) {
			t.Errorf("%s: Start = %v", when, err)
		}
		if err := s.Start("nope"); !errors.Is(err, jobs.ErrNotFound) {
			t.Errorf("%s: Start(unknown) = %v", when, err)
		}
	}
	check("before Run")
	cancel, done := runScheduler(t, c, s, 1)
	if err := s.Run(t.Context()); !errors.Is(err, jobs.ErrRunning) {
		t.Errorf("second Run = %v", err)
	}
	if err := s.Start("nope"); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("Start(unknown) = %v", err)
	}
	stopScheduler(t, cancel, done)
	check("after Run")

	// Run may be called again.
	cancel, done = runScheduler(t, c, s, 2)
	stopScheduler(t, cancel, done)

	ctx, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	var zero jobs.Scheduler
	if err := zero.Run(ctx); err != nil || len(zero.Status()) != 0 {
		t.Errorf("zero Scheduler: %v", err)
	}
}

// Meant for the race detector: Start and Status from many goroutines while the
// schedule fires.
func TestSchedulerConcurrentUse(t *testing.T) {
	t.Parallel()
	c := newFakeClock()
	var inside, overlaps atomic.Int32
	s := newScheduler(t, c, jobs.Task{Name: "a", Every: time.Minute, Run: func(context.Context) error {
		if inside.Add(1) > 1 {
			overlaps.Add(1)
		}
		inside.Add(-1)
		return nil
	}})
	cancel, done := runScheduler(t, c, s, 1)
	finished := make(chan struct{})
	for range 4 {
		go func() {
			defer func() { finished <- struct{}{} }()
			for range 100 {
				if err := s.Start("a"); err != nil && !errors.Is(err, jobs.ErrRunning) {
					t.Errorf("Start = %v", err)
				}
				s.Status()
				c.Advance(time.Minute)
			}
		}()
	}
	for range 4 {
		recv(t, finished)
	}
	stopScheduler(t, cancel, done)
	if overlaps.Load() != 0 {
		t.Errorf("%d overlapping runs", overlaps.Load())
	}
}

func TestNewSchedulerValidation(t *testing.T) {
	t.Parallel()
	ok := func(context.Context) error { return nil }
	for name, tc := range map[string]struct {
		tasks []jobs.Task
		want  error
	}{
		"empty name":        {[]jobs.Task{{Every: time.Second, Run: ok}}, jobs.ErrInvalidOption},
		"duplicate name":    {[]jobs.Task{{Name: "a", Every: time.Second, Run: ok}, {Name: "a", Every: time.Second, Run: ok}}, jobs.ErrInvalidOption},
		"zero interval":     {[]jobs.Task{{Name: "a", Run: ok}}, jobs.ErrInvalidInterval},
		"negative interval": {[]jobs.Task{{Name: "a", Every: -time.Second, Run: ok}}, jobs.ErrInvalidInterval},
		"nil function":      {[]jobs.Task{{Name: "a", Every: time.Second}}, jobs.ErrInvalidInterval},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if s, err := jobs.NewScheduler(tc.tasks, nil); !errors.Is(err, tc.want) || s != nil {
				t.Errorf("NewScheduler = %v, %v", s, err)
			}
		})
	}
}
