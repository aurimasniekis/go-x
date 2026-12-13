package jobs_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/jobs"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// start is the instant every test clock begins at.
var start = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

// watchdog is the real time a test waits for something that must happen; it
// only turns a hang into a failure and is never waited out.
const watchdog = 30 * time.Second

// fakeClock is a manual jobs.Clock whose tests can wait for pending timers.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []fakeTimer
	changed chan struct{}
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: start, changed: make(chan struct{})}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), ch: ch})
	close(c.changed)
	c.changed = make(chan struct{})
	return ch
}

// Advance moves the clock and fires the timers that came due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.at.After(c.now) {
			kept = append(kept, t)
			continue
		}
		t.ch <- c.now
	}
	c.timers = kept
}

// AwaitTimers blocks until at least n timers are pending.
func (c *fakeClock) AwaitTimers(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(watchdog)
	for {
		c.mu.Lock()
		have, changed := len(c.timers), c.changed
		c.mu.Unlock()
		if have >= n {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for %d pending timers, have %d", n, have)
		}
	}
}

// harness is a Runner over a throwaway database with a fake clock and a
// recorder of every event.
type harness struct {
	t      *testing.T
	db     *sql.DB
	clock  *fakeClock
	runner *jobs.Runner
	events chan jobs.Event
}

func newHarness(t *testing.T, opts ...jobs.Option) *harness {
	t.Helper()
	db := sqlitetest.Open(t).Write()
	if err := jobs.Install(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, db: db, clock: newFakeClock(), events: make(chan jobs.Event, 1024)}
	all := []jobs.Option{
		jobs.WithClock(h.clock),
		jobs.WithObserver(jobs.ObserverFunc(func(e jobs.Event) { h.events <- e })),
	}
	r, err := jobs.NewRunner(db, append(all, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	h.runner = r
	return h
}

// run starts Run and returns a stop function that cancels it and waits for it
// to return.
func (h *harness) run() (stop func()) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.t.Context())
	done := make(chan error, 1)
	go func() { done <- h.runner.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					h.t.Errorf("Run returned %v", err)
				}
			case <-time.After(watchdog):
				h.t.Error("Run did not return after cancel")
			}
		})
	}
	h.t.Cleanup(stop)
	return stop
}

// expect returns the next event of the given type, skipping others.
func (h *harness) expect(typ jobs.EventType) jobs.Event {
	h.t.Helper()
	deadline := time.After(watchdog)
	for {
		select {
		case e := <-h.events:
			if e.Type == typ {
				return e
			}
		case <-deadline:
			h.t.Fatalf("timed out waiting for event %q", typ)
		}
	}
}

// advance moves the clock and wakes Run, which may have missed the timers.
func (h *harness) advance(d time.Duration) {
	h.clock.Advance(d)
	h.runner.Wake()
}

func (h *harness) enqueue(kind string, payload string, opts jobs.EnqueueOptions) string {
	h.t.Helper()
	id, _, err := h.runner.Enqueue(h.t.Context(), nil, kind, []byte(payload), opts)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *harness) get(id string) jobs.Info {
	h.t.Helper()
	info, err := h.runner.Get(h.t.Context(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return info
}

func (h *harness) register(kind string, spec jobs.Spec, fn jobs.Handler) {
	h.t.Helper()
	if err := h.runner.Register(kind, spec, fn); err != nil {
		h.t.Fatal(err)
	}
}

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(watchdog):
		t.Fatal("timed out waiting on a channel")
		panic("unreachable")
	}
}
