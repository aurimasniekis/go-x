package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// Task is one periodic job of a Scheduler. (Job is the queue's job as a
// Handler sees it, hence the other name.)
type Task struct {
	// Name identifies the task in Start, Status and the logs. It must be set
	// and unique within a Scheduler.
	Name string
	// Description says what the task does, for listings. Optional.
	Description string
	// Every is the wait between the end of one run and the next scheduled
	// one. It must be positive.
	Every time.Duration
	// Run does the work. Its context is the one given to Scheduler.Run, so it
	// ends at shutdown. It must be set.
	Run func(ctx context.Context) error
}

// TaskStatus is the state of one task, as Scheduler.Status reports it. Times
// are in UTC and come from the Scheduler's Clock.
type TaskStatus struct {
	// Name, Description and Every are those of the Task.
	Name        string
	Description string
	Every       time.Duration
	// LastRun is when the latest run started, the current one included; zero
	// before the first run.
	LastRun time.Time
	// NextRun is when the next scheduled run is due; zero while the task is
	// running and while the Scheduler is not.
	NextRun time.Time
	// Duration is how long the latest finished run took.
	Duration time.Duration
	// LastError is the error text of the latest finished run; empty after a
	// success.
	LastError string
	// Running says that a run is in progress, or about to begin after Start.
	Running bool
	// Runs counts the finished runs, failed ones included.
	Runs int
	// Failures counts the runs that returned an error or panicked.
	Failures int
}

// SchedulerOption configures a Scheduler.
type SchedulerOption func(*schedulerConfig)

type schedulerConfig struct {
	clock Clock
	log   *slog.Logger
}

// WithSchedulerClock sets the time source of a Scheduler. The default is the
// system clock. A nil clock is ignored.
func WithSchedulerClock(c Clock) SchedulerOption {
	return func(cfg *schedulerConfig) {
		if c != nil {
			cfg.clock = c
		}
	}
}

// WithSchedulerLogger sets the logger that receives failures and panics of the
// tasks. Without it the Scheduler logs nothing.
func WithSchedulerLogger(l *slog.Logger) SchedulerOption {
	return func(cfg *schedulerConfig) { cfg.log = l }
}

// Scheduler runs a fixed set of periodic tasks that can be listed with Status
// and run on demand with Start. Each task has at most one run at a time,
// whether it was scheduled or started by hand; different tasks run in
// parallel. It keeps its state in memory only: a restart resets the schedule
// and the counters.
//
// A Scheduler is safe for concurrent use, also from inside a task. The zero
// value has no tasks.
type Scheduler struct {
	cfg    schedulerConfig
	tasks  []*scheduledTask
	byName map[string]*scheduledTask

	mu sync.Mutex
	// done is the Done channel of the context of the active Run, nil when
	// Run is not active.
	done   <-chan struct{}
	active bool
}

// scheduledTask is a Task and its state. status and start are guarded by
// Scheduler.mu (start's channel operations too).
type scheduledTask struct {
	task   Task
	status TaskStatus
	// start holds the request of Start until the task's loop takes it.
	start chan struct{}
}

// NewScheduler returns a Scheduler for tasks, which Status lists in this
// order. Nothing runs until Run.
//
// It returns an error wrapping ErrInvalidOption for an empty or duplicate
// name, and one wrapping ErrInvalidInterval for an Every of zero or less or a
// nil Run.
func NewScheduler(tasks []Task, opts ...SchedulerOption) (*Scheduler, error) {
	s := &Scheduler{
		cfg:    schedulerConfig{clock: systemClock{}},
		byName: make(map[string]*scheduledTask, len(tasks)),
	}
	for _, o := range opts {
		if o != nil {
			o(&s.cfg)
		}
	}
	for i, t := range tasks {
		switch {
		case t.Name == "":
			return nil, fmt.Errorf("%w: task %d has no name", ErrInvalidOption, i)
		case s.byName[t.Name] != nil:
			return nil, fmt.Errorf("%w: duplicate task name %q", ErrInvalidOption, t.Name)
		case t.Every <= 0 || t.Run == nil:
			return nil, fmt.Errorf("%w: %s every %v", ErrInvalidInterval, t.Name, t.Every)
		}
		st := &scheduledTask{
			task:   t,
			status: TaskStatus{Name: t.Name, Description: t.Description, Every: t.Every},
			start:  make(chan struct{}, 1),
		}
		s.tasks = append(s.tasks, st)
		s.byName[t.Name] = st
	}
	return s, nil
}

// Run runs every task each Every until ctx ends. The first scheduled run of a
// task is one interval after Run begins, and each later one an interval after
// the previous run, scheduled or started by hand, returned: a slow run is not
// followed by a burst. An error or a panic of a task is counted and logged and
// does not stop its schedule.
//
// When ctx ends, Start stops accepting requests, and Run waits for the running
// tasks to return; a task that ignores its context blocks it. A run that Start
// accepted just before still happens, with the ended context. Run then returns
// nil. It returns ErrRunning when the Scheduler is already running. It may be
// called again after it has returned; Status keeps its counts.
func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.active {
		s.mu.Unlock()
		return ErrRunning
	}
	s.active, s.done = true, ctx.Done()
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, t := range s.tasks {
		wg.Go(func() { s.loop(ctx, t) })
	}
	<-ctx.Done()
	wg.Wait()

	s.mu.Lock()
	s.active, s.done = false, nil
	s.mu.Unlock()
	return nil
}

// Start runs the named task now, without waiting for it: a nil return means a
// run will happen, and Status shows it as Running until it returns. The next
// scheduled run is one interval after that.
//
// It returns an error wrapping ErrNotFound for an unknown name, ErrNotRunning
// before Run, once Run's context has ended and after Run has returned, and
// ErrRunning when the task is already running. Nothing is queued in any of
// those cases.
func (s *Scheduler) Start(name string) error {
	t := s.byName[name]
	if t == nil {
		return fmt.Errorf("%w: task %q", ErrNotFound, name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active || isClosed(s.done) {
		return ErrNotRunning
	}
	if t.status.Running {
		return ErrRunning
	}
	t.status.Running = true
	t.status.NextRun = time.Time{}
	t.start <- struct{}{} // never blocks: Running guards the one slot
	return nil
}

// Status returns the state of every task, in the order given to NewScheduler.
func (s *Scheduler) Status() []TaskStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TaskStatus, len(s.tasks))
	for i, t := range s.tasks {
		out[i] = t.status
	}
	return out
}

// loop is the only caller of t's function, so runs cannot overlap.
func (s *Scheduler) loop(ctx context.Context, t *scheduledTask) {
	defer func() {
		s.mu.Lock()
		t.status.NextRun = time.Time{}
		s.mu.Unlock()
	}()
	for {
		s.mu.Lock()
		if !t.status.Running && ctx.Err() == nil { // else no run is scheduled
			t.status.NextRun = s.cfg.clock.Now().UTC().Add(t.task.Every)
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-t.start:
			s.run(ctx, t)
			continue
		case <-s.cfg.clock.After(t.task.Every):
		}
		// More than one case can be ready. After cancel, only a run that
		// Start already accepted still happens.
		s.mu.Lock()
		requested := false
		select {
		case <-t.start:
			requested = true
		default:
		}
		stop := ctx.Err() != nil
		if !stop {
			t.status.Running = true
		}
		s.mu.Unlock()
		if requested || !stop {
			s.run(ctx, t)
		}
		if stop {
			return
		}
	}
}

// run calls the task once and records the result. Running is already set.
func (s *Scheduler) run(ctx context.Context, t *scheduledTask) {
	begin := s.cfg.clock.Now().UTC()
	s.mu.Lock()
	t.status.LastRun = begin
	t.status.NextRun = time.Time{}
	s.mu.Unlock()

	log := s.cfg.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	log = log.With(slog.String("task", t.task.Name))
	err := func() (err error) {
		defer func() {
			if v := recover(); v != nil {
				err = fmt.Errorf("%w: %v", ErrPanic, v)
				log.Error("jobs: task panicked", slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
			}
		}()
		return t.task.Run(ctx)
	}()
	if err != nil && ctx.Err() == nil {
		log.Warn("jobs: task failed", slog.Any("error", err))
	}
	took := s.cfg.clock.Now().Sub(begin)

	s.mu.Lock()
	defer s.mu.Unlock()
	t.status.Running = false
	t.status.Duration = took
	t.status.Runs++
	t.status.LastError = ""
	if err != nil {
		t.status.Failures++
		t.status.LastError = err.Error()
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
