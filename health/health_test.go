package health_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/health"
)

var errDown = errors.New("connection refused")

func ok(context.Context) error { return nil }

func failing(err error) func(context.Context) error {
	return func(context.Context) error { return err }
}

func ready(t *testing.T, opts ...health.Option) *health.Checker {
	t.Helper()
	c := health.New(opts...)
	c.MarkReady()
	return c
}

func TestCheckOutcomes(t *testing.T) {
	t.Parallel()
	blocked := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	tests := []struct {
		name       string
		check      health.Check
		wantStatus health.CheckStatus
		wantCode   string
		wantDetail string
	}{
		{"ok", health.Check{Required: true, Func: ok}, health.CheckOK, "", ""},
		{"required error", health.Check{Required: true, Func: failing(errDown)}, health.CheckFailed, health.CodeCheckFailed, "connection refused"},
		{"optional error", health.Check{Func: failing(errDown)}, health.CheckDegraded, health.CodeCheckFailed, "connection refused"},
		{"fail code", health.Check{Required: true, Func: failing(health.Fail("db_down", errDown))}, health.CheckFailed, "db_down", "db_down: connection refused"},
		{"fail code wrapped", health.Check{Required: true, Func: failing(fmtWrap(health.Fail("db_down", nil)))}, health.CheckFailed, "db_down", "ping: db_down"},
		{"degrade required", health.Check{Required: true, Func: failing(health.Degrade("busy", errDown))}, health.CheckDegraded, "busy", "busy: connection refused"},
		{"fail optional", health.Check{Func: failing(health.Fail("db_down", nil))}, health.CheckDegraded, "db_down", "db_down"},
		{"invalid code", health.Check{Required: true, Func: failing(health.Fail("Not A Code", nil))}, health.CheckFailed, health.CodeCheckFailed, "Not A Code"},
		{"empty code", health.Check{Required: true, Func: failing(health.Fail("", errDown))}, health.CheckFailed, health.CodeCheckFailed, ": connection refused"},
		{"long code", health.Check{Required: true, Func: failing(health.Fail(strings.Repeat("a", 33), nil))}, health.CheckFailed, health.CodeCheckFailed, strings.Repeat("a", 33)},
		{"panic", health.Check{Required: true, Func: func(context.Context) error { panic("boom") }}, health.CheckFailed, health.CodePanic, "panic: boom"},
		{"timeout", health.Check{Required: true, Timeout: time.Millisecond, Func: blocked}, health.CheckFailed, health.CodeTimeout, "context deadline exceeded"},
		{"own deadline error", health.Check{Required: true, Func: failing(context.DeadlineExceeded)}, health.CheckFailed, health.CodeTimeout, "context deadline exceeded"},
		{"own canceled error", health.Check{Func: failing(context.Canceled)}, health.CheckDegraded, health.CodeCanceled, "context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := ready(t)
			tt.check.Name = "dep"
			c.MustAdd(tt.check)
			rep := c.Evaluate(t.Context())
			if len(rep.Checks) != 1 {
				t.Fatalf("checks = %+v", rep.Checks)
			}
			got := rep.Checks[0]
			if got.Name != "dep" || got.Required != tt.check.Required || got.Status != tt.wantStatus ||
				got.Code != tt.wantCode || got.Detail != tt.wantDetail {
				t.Errorf("result = %+v, want status %q code %q detail %q", got, tt.wantStatus, tt.wantCode, tt.wantDetail)
			}
		})
	}
}

func fmtWrap(err error) error { return &wrapped{err} }

type wrapped struct{ err error }

func (w *wrapped) Error() string { return "ping: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

func TestOverallStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		checks []health.Check
		want   health.Status
	}{
		{"no checks", nil, health.StatusReady},
		{"all ok", []health.Check{{Name: "a", Required: true, Func: ok}, {Name: "b", Func: ok}}, health.StatusReady},
		{"optional fails", []health.Check{{Name: "a", Required: true, Func: ok}, {Name: "b", Func: failing(errDown)}}, health.StatusDegraded},
		{"required fails", []health.Check{{Name: "a", Required: true, Func: failing(errDown)}, {Name: "b", Func: ok}}, health.StatusFailed},
		{"failed beats degraded", []health.Check{{Name: "a", Func: failing(errDown)}, {Name: "b", Required: true, Func: failing(errDown)}, {Name: "c", Func: failing(errDown)}}, health.StatusFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newFakeClock()
			c := ready(t, health.WithClock(clk))
			c.MustAdd(tt.checks...)
			rep := c.Evaluate(t.Context())
			if rep.Status != tt.want {
				t.Errorf("status = %q, want %q", rep.Status, tt.want)
			}
			if !rep.CheckedAt.Equal(clk.Now()) || len(rep.Checks) != len(tt.checks) {
				t.Errorf("report = %+v", rep)
			}
			for i := range rep.Checks {
				if rep.Checks[i].Name != tt.checks[i].Name {
					t.Errorf("check %d = %q, want registration order", i, rep.Checks[i].Name)
				}
			}
		})
	}
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c := health.New()
	c.MustAdd(health.Check{Name: "a", Required: true, Func: func(context.Context) error {
		calls.Add(1)
		return nil
	}})
	steps := []struct {
		do   func()
		want health.Status
	}{
		{func() {}, health.StatusStarting},
		{c.MarkReady, health.StatusReady},
		{c.MarkReady, health.StatusReady},
		{c.MarkStopping, health.StatusStopping},
		{c.MarkReady, health.StatusStopping},
	}
	for i, s := range steps {
		s.do()
		rep := c.Refresh(t.Context())
		if rep.Status != s.want || rep.Checks == nil {
			t.Errorf("step %d: report = %+v, want %q", i, rep, s.want)
		}
		if snap := c.Snapshot(); snap.Status != s.want {
			t.Errorf("step %d: snapshot = %q, want %q", i, snap.Status, s.want)
		}
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("check ran %d times, want 2 (only while ready)", n)
	}
}

func TestMarkStoppingDuringEvaluation(t *testing.T) {
	t.Parallel()
	c := ready(t)
	c.MustAdd(health.Check{Name: "a", Func: func(context.Context) error {
		c.MarkStopping()
		return nil
	}})
	if rep := c.Evaluate(t.Context()); rep.Status != health.StatusStopping || len(rep.Checks) != 0 {
		t.Errorf("report = %+v, want stopping", rep)
	}
}

func counter(n *atomic.Int32) func(context.Context) error {
	return func(context.Context) error {
		n.Add(1)
		return nil
	}
}

func TestCache(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	var calls atomic.Int32
	c := ready(t, health.WithClock(clk), health.WithCacheTTL(time.Second))
	c.MustAdd(health.Check{Name: "a", Func: counter(&calls)})
	want := func(n int32, step string) {
		t.Helper()
		if got := calls.Load(); got != n {
			t.Fatalf("%s: %d runs, want %d", step, got, n)
		}
	}
	first := c.Evaluate(t.Context())
	c.Evaluate(t.Context())
	want(1, "within TTL")
	first.Checks[0].Name = "mutated"
	if c.Evaluate(t.Context()).Checks[0].Name != "a" {
		t.Fatal("callers share the cached slice")
	}
	clk.Advance(999 * time.Millisecond)
	c.Evaluate(t.Context())
	want(1, "just before TTL")
	clk.Advance(time.Millisecond)
	c.Evaluate(t.Context())
	want(2, "at TTL")
	c.Refresh(t.Context())
	want(3, "refresh")
	c.Evaluate(t.Context())
	want(3, "after refresh")
	c.MustAdd(health.Check{Name: "b", Func: ok})
	if rep := c.Evaluate(t.Context()); len(rep.Checks) != 2 {
		t.Fatalf("after Add: %+v", rep)
	}
	want(4, "after add")
	clk.Advance(-time.Hour)
	c.Evaluate(t.Context())
	want(5, "clock went back")
}

func TestCacheDisabled(t *testing.T) {
	t.Parallel()
	for _, ttl := range []time.Duration{0, -time.Second} {
		var calls atomic.Int32
		c := ready(t, health.WithClock(newFakeClock()), health.WithCacheTTL(ttl))
		c.MustAdd(health.Check{Name: "a", Func: counter(&calls)})
		c.Evaluate(t.Context())
		c.Evaluate(t.Context())
		if n := calls.Load(); n != 2 {
			t.Errorf("ttl %v: %d runs, want 2", ttl, n)
		}
	}
}

func TestCanceledEvaluationNotCached(t *testing.T) {
	t.Parallel()
	c := ready(t, health.WithClock(newFakeClock()))
	c.MustAdd(health.Check{Name: "a", Required: true, Func: func(ctx context.Context) error { return ctx.Err() }})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rep := c.Evaluate(ctx)
	if rep.Status != health.StatusFailed || rep.Checks[0].Code != health.CodeCanceled {
		t.Errorf("canceled evaluation = %+v", rep)
	}
	if snap := c.Snapshot(); snap.Status != health.StatusUnknown {
		t.Errorf("snapshot after canceled evaluation = %+v, want unknown", snap)
	}
	if rep := c.Evaluate(t.Context()); rep.Status != health.StatusReady {
		t.Errorf("next evaluation = %+v, want ready", rep)
	}
}

func TestAbandonedCheckNotRestarted(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var calls atomic.Int32
	c := ready(t, health.WithCacheTTL(0))
	c.MustAdd(health.Check{Name: "stuck", Required: true, Timeout: time.Millisecond, Func: func(context.Context) error {
		calls.Add(1)
		<-release // ignores ctx
		return nil
	}})
	first := c.Evaluate(t.Context())
	second := c.Evaluate(t.Context())
	close(release)
	if first.Checks[0].Code != health.CodeTimeout || second.Checks[0].Code != health.CodeTimeout {
		t.Errorf("results = %+v, %+v", first.Checks[0], second.Checks[0])
	}
	if !strings.Contains(second.Checks[0].Detail, "previous run") {
		t.Errorf("second detail = %q", second.Checks[0].Detail)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("check started %d times, want 1", n)
	}
}

func TestAbandonedCheckAwaited(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var calls atomic.Int32
	c := ready(t, health.WithCacheTTL(0))
	c.MustAdd(health.Check{Name: "slow", Required: true, Timeout: time.Hour, Func: func(context.Context) error {
		calls.Add(1)
		<-release // ignores ctx
		return nil
	}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if rep := c.Evaluate(ctx); rep.Checks[0].Code != health.CodeCanceled {
		t.Fatalf("canceled run = %+v", rep.Checks[0])
	}
	close(release)
	// The next run waits for the abandoned one, then runs the check again.
	if rep := c.Evaluate(t.Context()); rep.Status != health.StatusReady {
		t.Errorf("next run = %+v", rep)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("check started %d times, want 2", n)
	}
}

func TestDefaultTimeout(t *testing.T) {
	t.Parallel()
	c := ready(t, health.WithTimeout(time.Hour), health.WithTimeout(0))
	c.MustAdd(health.Check{Name: "a", Required: true, Func: func(ctx context.Context) error {
		dl, ok := ctx.Deadline()
		if left := time.Until(dl); !ok || left > time.Hour || left < 30*time.Minute {
			return errors.New("missing default deadline")
		}
		return nil
	}})
	if rep := c.Evaluate(t.Context()); rep.Status != health.StatusReady {
		t.Errorf("report = %+v", rep)
	}
}

func TestDuration(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	c := ready(t, health.WithClock(clk))
	c.MustAdd(health.Check{Name: "slow", Func: func(context.Context) error {
		clk.Advance(1500 * time.Microsecond)
		return nil
	}})
	if got := c.Evaluate(t.Context()).Checks[0].DurationMS; got != 1.5 {
		t.Errorf("duration = %v ms, want 1.5", got)
	}
}

func TestAdd(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		checks []health.Check
		want   error
	}{
		{"simple", []health.Check{{Name: "db", Func: ok}}, nil},
		{"dotted", []health.Check{{Name: "disk.data_dir", Func: ok}}, nil},
		{"hyphen and digits", []health.Check{{Name: "upstream.billing-api2", Func: ok}}, nil},
		{"max length", []health.Check{{Name: strings.Repeat("a", health.MaxNameLen), Func: ok}}, nil},
		{"empty", []health.Check{{Name: "", Func: ok}}, health.ErrInvalidCheck},
		{"too long", []health.Check{{Name: strings.Repeat("a", health.MaxNameLen+1), Func: ok}}, health.ErrInvalidCheck},
		{"upper case", []health.Check{{Name: "DB", Func: ok}}, health.ErrInvalidCheck},
		{"leading digit", []health.Check{{Name: "1db", Func: ok}}, health.ErrInvalidCheck},
		{"empty segment", []health.Check{{Name: "disk..data", Func: ok}}, health.ErrInvalidCheck},
		{"trailing dot", []health.Check{{Name: "disk.", Func: ok}}, health.ErrInvalidCheck},
		{"space", []health.Check{{Name: "my db", Func: ok}}, health.ErrInvalidCheck},
		{"nil func", []health.Check{{Name: "db"}}, health.ErrInvalidCheck},
		{"duplicate existing", []health.Check{{Name: "taken", Func: ok}}, health.ErrDuplicateCheck},
		{"duplicate in call", []health.Check{{Name: "x", Func: ok}, {Name: "x", Func: ok}}, health.ErrDuplicateCheck},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := ready(t)
			c.MustAdd(health.Check{Name: "taken", Func: ok})
			err := c.Add(tt.checks...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Add = %v, want %v", err, tt.want)
			}
			wantChecks := 1
			if err == nil {
				wantChecks += len(tt.checks)
			}
			if n := len(c.Evaluate(t.Context()).Checks); n != wantChecks {
				t.Errorf("%d checks registered, want %d", n, wantChecks)
			}
		})
	}
}

func TestMustAddPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		err, _ := recover().(error)
		if !errors.Is(err, health.ErrInvalidCheck) {
			t.Errorf("recovered %v, want ErrInvalidCheck", err)
		}
	}()
	health.New().MustAdd(health.Check{Name: "Bad"})
}

func TestSnapshot(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	c := ready(t, health.WithClock(clk))
	c.MustAdd(health.Check{Name: "a", Func: failing(errDown)})
	if s := c.Snapshot(); s.Status != health.StatusUnknown || s.Checks == nil {
		t.Fatalf("before evaluation: %+v", s)
	}
	rep := c.Evaluate(t.Context())
	snap := c.Snapshot()
	if snap.Status != health.StatusDegraded || len(snap.Checks) != 1 || snap.Checks[0] != rep.Checks[0] {
		t.Errorf("snapshot = %+v, want %+v", snap, rep)
	}
	clk.Advance(time.Hour) // a stale cache is still the last evaluation
	if s := c.Snapshot(); s.Status != health.StatusDegraded {
		t.Errorf("stale snapshot = %+v", s)
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	var calls atomic.Int32
	c := health.New(health.WithClock(clk))
	c.MustAdd(health.Check{Name: "a", Func: counter(&calls)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx, 0)
	}()
	<-clk.waiting // starting: no checks run
	if n := calls.Load(); n != 0 {
		t.Fatalf("ran %d checks while starting", n)
	}
	c.MarkReady()
	clk.Advance(health.DefaultInterval)
	<-clk.waiting
	if n := calls.Load(); n != 1 {
		t.Fatalf("after first tick: %d runs", n)
	}
	clk.Advance(health.DefaultInterval - time.Nanosecond)
	clk.Advance(time.Nanosecond)
	<-clk.waiting
	if n := calls.Load(); n != 2 {
		t.Fatalf("after second tick: %d runs", n)
	}
	if s := c.Snapshot(); s.Status != health.StatusReady {
		t.Errorf("snapshot = %+v", s)
	}
	cancel()
	<-done
}

func TestRunInterval(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	var calls atomic.Int32
	c := ready(t, health.WithClock(clk))
	c.MustAdd(health.Check{Name: "a", Func: counter(&calls)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx, time.Minute)
	}()
	<-clk.waiting
	clk.Advance(59 * time.Second)
	if n := calls.Load(); n != 1 {
		t.Fatalf("before interval: %d runs", n)
	}
	clk.Advance(time.Second)
	<-clk.waiting
	if n := calls.Load(); n != 2 {
		t.Fatalf("after interval: %d runs", n)
	}
	cancel()
	<-done
}

func TestLogger(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	var fail atomic.Bool
	c := ready(t, health.WithLogger(log), health.WithCacheTTL(0))
	c.MustAdd(health.Check{Name: "db", Required: true, Func: func(context.Context) error {
		if fail.Load() {
			return health.Fail("db_down", errDown)
		}
		return nil
	}})
	c.Evaluate(t.Context()) // ok: not logged
	fail.Store(true)
	c.Evaluate(t.Context()) // fails: logged
	c.Evaluate(t.Context()) // still failing: not logged
	fail.Store(false)
	c.Evaluate(t.Context()) // recovers: logged
	want := "level=WARN msg=\"health check failed\" check=db required=true code=db_down error=\"db_down: connection refused\"\n" +
		"level=INFO msg=\"health check recovered\" check=db\n"
	if got := buf.String(); got != want {
		t.Errorf("log:\n%s\nwant:\n%s", got, want)
	}
}

func TestOptionsIgnoreInvalid(t *testing.T) {
	t.Parallel()
	c := health.New(health.WithClock(nil), health.WithDegradedStatus(42), health.WithDegradedStatus(302), health.WithDegradedStatus(404), health.WithDegradedStatus(600))
	if got := c.HTTPStatus(health.StatusDegraded); got != 200 {
		t.Errorf("degraded status = %d, want default 200", got)
	}
	c.MarkReady()
	if rep := c.Evaluate(t.Context()); rep.CheckedAt.Location() != time.UTC || rep.CheckedAt.IsZero() {
		t.Errorf("system clock: checked_at = %v, want UTC", rep.CheckedAt)
	}
}

func TestErrorType(t *testing.T) {
	t.Parallel()
	err := health.Degrade("busy", errDown)
	he, ok := errors.AsType[*health.Error](err)
	if !ok || he.Code != "busy" || !he.Degraded || !errors.Is(err, errDown) || err.Error() != "busy: connection refused" {
		t.Errorf("Degrade = %#v", err)
	}
	if err := health.Fail("x", nil); err.Error() != "x" || errors.Unwrap(err) != nil {
		t.Errorf("Fail without detail = %v", err)
	}
}

func TestCanceledEvaluationIsNotLogged(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	started := make(chan struct{})
	var block atomic.Bool
	c := ready(t, health.WithLogger(log), health.WithCacheTTL(0))
	c.MustAdd(health.Check{Name: "db", Required: true, Func: func(ctx context.Context) error {
		if !block.Load() {
			return nil
		}
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}})
	c.Evaluate(t.Context()) // healthy
	block.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Evaluate(ctx)
	}()
	<-started
	cancel() // the client disconnects mid-evaluation
	<-done
	block.Store(false)
	c.Evaluate(t.Context()) // healthy again
	if got := buf.String(); got != "" {
		t.Errorf("canceled evaluation logged:\n%s", got)
	}
}

func TestWaiterHonorsItsContext(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{})
	c := ready(t, health.WithCacheTTL(0), health.WithTimeout(time.Minute))
	c.MustAdd(health.Check{Name: "slow", Required: true, Func: func(ctx context.Context) error {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}})
	first := make(chan health.Report, 1)
	go func() { first <- c.Evaluate(t.Context()) }()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rep := c.Evaluate(ctx) // queued behind the running evaluation: gives up at once
	if rep.Status != health.StatusUnknown {
		t.Errorf("waiter status = %q, want %q", rep.Status, health.StatusUnknown)
	}
	close(release)
	if rep := <-first; rep.Status != health.StatusReady {
		t.Errorf("first status = %q", rep.Status)
	}
}

func TestStillRunningReportsElapsed(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	c := ready(t, health.WithCacheTTL(0), health.WithTimeout(20*time.Millisecond))
	c.MustAdd(health.Check{Name: "hung", Required: true, Func: func(context.Context) error {
		<-release // ignores its context
		return nil
	}})
	c.Evaluate(t.Context()) // abandoned at its timeout
	rep := c.Evaluate(t.Context())
	close(release)
	if got := rep.Checks[0]; got.Code != health.CodeTimeout || got.DurationMS < 10 {
		t.Errorf("still-running result = %+v, want a timeout with its elapsed duration", got)
	}
}
