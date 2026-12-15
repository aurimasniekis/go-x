package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/jobs"
)

func TestRunSucceeds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	got := make(chan jobs.Job, 1)
	h.register("greet", jobs.Spec{}, func(_ context.Context, j jobs.Job) error {
		got <- j
		return nil
	})
	id := h.enqueue("greet", `{"name":"ada"}`, jobs.EnqueueOptions{CorrelationID: "req-1"})
	h.run()

	j := recv(t, got)
	if j.ID != id || j.Kind != "greet" || j.Attempt != 1 || j.MaxAttempts != jobs.DefaultMaxAttempts ||
		j.CorrelationID != "req-1" || string(j.Payload) != `{"name":"ada"}` {
		t.Fatalf("job = %+v", j)
	}
	if !j.RunAt.Equal(start) || !j.CreatedAt.Equal(start) {
		t.Errorf("times = %v, %v", j.RunAt, j.CreatedAt)
	}
	var p struct{ Name string }
	if err := j.UnmarshalPayload(&p); err != nil || p.Name != "ada" {
		t.Errorf("UnmarshalPayload = %+v, %v", p, err)
	}
	h.expect(jobs.EventSucceeded)
	info := h.get(id)
	if info.State != jobs.StateSucceeded || info.LastError != "" || !info.LeaseUntil.IsZero() {
		t.Errorf("info = %+v", info)
	}
}

func TestEnqueueInTransaction(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := t.Context()

	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	rolledBack, _, err := h.runner.Enqueue(ctx, tx, "x", nil, jobs.EnqueueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Get(ctx, rolledBack); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("Get after rollback = %v, want ErrNotFound", err)
	}

	tx, err = h.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	committed, _, err := h.runner.Enqueue(ctx, tx, "x", nil, jobs.EnqueueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if info := h.get(committed); info.State != jobs.StateQueued || len(info.Payload) != 0 {
		t.Errorf("info = %+v", info)
	}
}

func TestEnqueueValidation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for name, tc := range map[string]struct {
		kind string
		opts jobs.EnqueueOptions
	}{
		"empty kind":            {"", jobs.EnqueueOptions{}},
		"negative max attempts": {"x", jobs.EnqueueOptions{MaxAttempts: -1}},
	} {
		if _, _, err := h.runner.Enqueue(t.Context(), nil, tc.kind, nil, tc.opts); !errors.Is(err, jobs.ErrInvalidOption) {
			t.Errorf("%s: err = %v, want ErrInvalidOption", name, err)
		}
	}
}

func TestEnqueueDedup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	got := make(chan string, 4)
	h.register("sync", jobs.Spec{}, func(_ context.Context, j jobs.Job) error {
		got <- j.ID
		return nil
	})
	ctx := t.Context()
	opts := jobs.EnqueueOptions{DedupKey: "account-7"}

	id1, created, err := h.runner.Enqueue(ctx, nil, "sync", nil, opts)
	if err != nil || !created {
		t.Fatalf("first = %v, %v", created, err)
	}
	id2, created, err := h.runner.Enqueue(ctx, nil, "sync", nil, opts)
	if err != nil || created || id2 != id1 {
		t.Fatalf("second = %q (want %q), %v, %v", id2, id1, created, err)
	}
	// The key is per kind, and jobs without a key never collide.
	if _, created, err := h.runner.Enqueue(ctx, nil, "other", nil, opts); err != nil || !created {
		t.Fatalf("other kind = %v, %v", created, err)
	}
	for range 2 {
		if _, created, err := h.runner.Enqueue(ctx, nil, "sync", nil, jobs.EnqueueOptions{}); err != nil || !created {
			t.Fatalf("no key = %v, %v", created, err)
		}
	}

	h.run()
	for range 3 { // the keyed job and the two unkeyed ones
		recv(t, got)
	}
	h.expect(jobs.EventSucceeded)
	h.expect(jobs.EventSucceeded)
	h.expect(jobs.EventSucceeded)
	// Once the first job finished, the key is free again.
	id3, created, err := h.runner.Enqueue(ctx, nil, "sync", nil, opts)
	if err != nil || !created || id3 == id1 {
		t.Fatalf("after success = %q, %v, %v", id3, created, err)
	}
}

func TestFutureRunAt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	got := make(chan time.Time, 1)
	h.register("later", jobs.Spec{}, func(_ context.Context, j jobs.Job) error {
		got <- h.clock.Now()
		return nil
	})
	id := h.enqueue("later", "", jobs.EnqueueOptions{RunAt: start.Add(time.Hour)})
	h.run()
	h.clock.AwaitTimers(t, 1) // the first poll found nothing due
	if s := h.get(id).State; s != jobs.StateQueued {
		t.Fatalf("state = %v, want queued", s)
	}
	h.advance(59 * time.Minute)
	h.advance(time.Minute)
	if at := recv(t, got); !at.Equal(start.Add(time.Hour)) {
		t.Errorf("ran at %v", at)
	}
}

func TestWakeSkipsPolling(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	got := make(chan struct{}, 1)
	h.register("ping", jobs.Spec{}, func(context.Context, jobs.Job) error {
		got <- struct{}{}
		return nil
	})
	h.run()
	h.clock.AwaitTimers(t, 1) // idle: waiting for the next poll
	h.enqueue("ping", "", jobs.EnqueueOptions{})
	h.runner.Wake()
	recv(t, got)
}

func TestRetryThenSuccess(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithBackoff(backoff.Policy{Base: 10 * time.Second, Factor: 2}))
	var calls atomic.Int32
	h.register("flaky", jobs.Spec{MaxAttempts: 3}, func(_ context.Context, j jobs.Job) error {
		if n := calls.Add(1); n < 3 {
			return fmt.Errorf("boom %d", n)
		}
		return nil
	})
	id := h.enqueue("flaky", "", jobs.EnqueueOptions{})
	h.run()

	ev := h.expect(jobs.EventRetry)
	if want := start.Add(10 * time.Second); !ev.RetryAt.Equal(want) || ev.Job.Attempt != 1 {
		t.Fatalf("first retry = %+v, want at %v", ev, want)
	}
	if info := h.get(id); info.State != jobs.StateQueued || info.LastError != "boom 1" || !info.RunAt.Equal(start.Add(10*time.Second)) {
		t.Fatalf("after first failure = %+v", info)
	}
	h.advance(9 * time.Second) // not due yet
	h.advance(time.Second)
	ev = h.expect(jobs.EventRetry)
	if want := start.Add(30 * time.Second); !ev.RetryAt.Equal(want) {
		t.Fatalf("second retry at %v, want %v (doubled)", ev.RetryAt, want)
	}
	h.advance(20 * time.Second)
	h.expect(jobs.EventSucceeded)
	if info := h.get(id); info.State != jobs.StateSucceeded || info.Attempt != 3 {
		t.Errorf("final = %+v", info)
	}
}

func TestAttemptsExhausted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithBackoff(backoff.Policy{Base: time.Second}))
	h.register("bad", jobs.Spec{MaxAttempts: 2}, func(context.Context, jobs.Job) error { return errors.New("nope") })
	id := h.enqueue("bad", "", jobs.EnqueueOptions{})
	h.run()
	h.expect(jobs.EventRetry)
	h.advance(time.Second)
	ev := h.expect(jobs.EventFailed)
	if ev.Job.Attempt != 2 {
		t.Errorf("failed at attempt %d", ev.Job.Attempt)
	}
	if info := h.get(id); info.State != jobs.StateFailed || info.LastError != "nope" {
		t.Errorf("info = %+v", info)
	}
}

func TestEnqueueMaxAttemptsOverride(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.register("bad", jobs.Spec{MaxAttempts: 9}, func(context.Context, jobs.Job) error { return errors.New("nope") })
	id := h.enqueue("bad", "", jobs.EnqueueOptions{MaxAttempts: 1})
	h.run()
	h.expect(jobs.EventFailed)
	if info := h.get(id); info.MaxAttempts != 1 || info.State != jobs.StateFailed {
		t.Errorf("info = %+v", info)
	}
}

func TestPermanentFailsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cause := errors.New("bad payload")
	h.register("strict", jobs.Spec{MaxAttempts: 5}, func(context.Context, jobs.Job) error { return jobs.Permanent(cause) })
	id := h.enqueue("strict", "", jobs.EnqueueOptions{})
	h.run()
	ev := h.expect(jobs.EventFailed)
	if !errors.Is(ev.Err, cause) || !jobs.IsPermanent(ev.Err) {
		t.Errorf("event error = %v", ev.Err)
	}
	if info := h.get(id); info.State != jobs.StateFailed || info.Attempt != 1 {
		t.Errorf("info = %+v", info)
	}
}

func TestRequestedDelayWins(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithBackoff(backoff.Policy{Base: time.Second}))
	h.register("limited", jobs.Spec{}, func(context.Context, jobs.Job) error {
		return backoff.RetryAfter(errors.New("429"), 90*time.Second)
	})
	h.enqueue("limited", "", jobs.EnqueueOptions{})
	h.run()
	if ev := h.expect(jobs.EventRetry); !ev.RetryAt.Equal(start.Add(90 * time.Second)) {
		t.Errorf("retry at %v", ev.RetryAt)
	}
}

func TestPanicIsRecovered(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithBackoff(backoff.Policy{Base: time.Second}))
	var calls atomic.Int32
	h.register("crashy", jobs.Spec{}, func(context.Context, jobs.Job) error {
		if calls.Add(1) == 1 {
			panic("kaboom")
		}
		return nil
	})
	id := h.enqueue("crashy", "", jobs.EnqueueOptions{})
	h.run()
	ev := h.expect(jobs.EventPanic)
	if !errors.Is(ev.Err, jobs.ErrPanic) {
		t.Errorf("panic error = %v", ev.Err)
	}
	h.expect(jobs.EventRetry)
	h.advance(time.Second)
	h.expect(jobs.EventSucceeded)
	if s := h.get(id).State; s != jobs.StateSucceeded {
		t.Errorf("state = %v", s)
	}
}

func TestHandlerTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.register("slow", jobs.Spec{MaxAttempts: 1, Timeout: time.Millisecond}, func(ctx context.Context, _ jobs.Job) error {
		<-ctx.Done()
		return ctx.Err()
	})
	id := h.enqueue("slow", "", jobs.EnqueueOptions{})
	h.run()
	h.expect(jobs.EventFailed)
	if info := h.get(id); info.State != jobs.StateFailed || info.LastError != context.DeadlineExceeded.Error() {
		t.Errorf("info = %+v", info)
	}
}

func TestOnlyRegisteredKindsRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.register("mine", jobs.Spec{}, func(context.Context, jobs.Job) error { return nil })
	theirs := h.enqueue("theirs", "", jobs.EnqueueOptions{})
	mine := h.enqueue("mine", "", jobs.EnqueueOptions{})
	h.run()
	h.expect(jobs.EventSucceeded)
	if s := h.get(mine).State; s != jobs.StateSucceeded {
		t.Errorf("mine = %v", s)
	}
	if info := h.get(theirs); info.State != jobs.StateQueued || info.Attempt != 0 {
		t.Errorf("theirs = %+v", info)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	t.Parallel()
	const limit, total = 3, 8
	h := newHarness(t, jobs.WithConcurrency(limit))
	var current, peak atomic.Int32
	started := make(chan struct{}, total)
	release := make(chan struct{})
	h.register("work", jobs.Spec{}, func(context.Context, jobs.Job) error {
		n := current.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		started <- struct{}{}
		<-release
		current.Add(-1)
		return nil
	})
	for range total {
		h.enqueue("work", "", jobs.EnqueueOptions{})
	}
	h.run()
	for range limit {
		recv(t, started)
	}
	if n := current.Load(); n != limit {
		t.Fatalf("running = %d, want %d", n, limit)
	}
	close(release)
	for range total - limit {
		recv(t, started)
	}
	for range total {
		h.expect(jobs.EventSucceeded)
	}
	if p := peak.Load(); p != limit {
		t.Errorf("peak concurrency = %d, want %d", p, limit)
	}
}

func TestEveryJobRunsOnceAcrossRunners(t *testing.T) {
	t.Parallel()
	const total = 120
	h := newHarness(t, jobs.WithConcurrency(4))
	second, err := jobs.NewRunner(h.db, jobs.WithClock(h.clock), jobs.WithConcurrency(4))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	done := make(chan struct{}, total)
	handler := func(_ context.Context, j jobs.Job) error {
		mu.Lock()
		seen[j.ID]++
		mu.Unlock()
		done <- struct{}{}
		return nil
	}
	h.register("count", jobs.Spec{}, handler)
	if err := second.Register("count", jobs.Spec{}, handler); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for range total {
		ids[h.enqueue("count", "", jobs.EnqueueOptions{})] = true
	}
	h.run()
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	go func() { finished <- second.Run(ctx) }()
	for range total {
		recv(t, done)
	}
	cancel()
	if err := recv(t, finished); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != total {
		t.Fatalf("ran %d distinct jobs, want %d", len(seen), total)
	}
	for id, n := range seen {
		if n != 1 || !ids[id] {
			t.Errorf("job %s ran %d times (known: %v)", id, n, ids[id])
		}
	}
}

// A statement of ReleaseOrphanedLeases that fails after another one has
// committed must not lose the events of the one that succeeded.
func TestReleaseOrphanedLeasesReportsFailedWhenRequeueErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	spent := h.enqueue("x", "", jobs.EnqueueOptions{MaxAttempts: 1})
	retry := h.enqueue("x", "", jobs.EnqueueOptions{MaxAttempts: 3})
	past := start.Add(-time.Second).UnixMilli()
	for _, id := range []string{spent, retry} {
		if _, err := h.db.ExecContext(t.Context(),
			"UPDATE jobs SET state = 'running', attempts = 1, lease_expires_at = ? WHERE id = ?", past, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.db.ExecContext(t.Context(), `CREATE TRIGGER no_requeue BEFORE UPDATE ON jobs
WHEN NEW.state = 'queued' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	requeued, failed, err := h.runner.ReleaseOrphanedLeases(t.Context())
	if err == nil || requeued != 0 || failed != 1 {
		t.Fatalf("released = %d requeued, %d failed, %v", requeued, failed, err)
	}
	if e := h.expect(jobs.EventFailed); e.Job.ID != spent || e.Job.Kind != "x" {
		t.Errorf("event = %+v", e)
	}
}

// A handler that ends its goroutine with runtime.Goexit must free its slot.
func TestGoexitFreesConcurrencySlot(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithConcurrency(1))
	done := make(chan struct{})
	h.register("exit", jobs.Spec{}, func(context.Context, jobs.Job) error {
		runtime.Goexit()
		return nil
	})
	h.register("ok", jobs.Spec{}, func(context.Context, jobs.Job) error {
		close(done)
		return nil
	})
	h.enqueue("exit", "", jobs.EnqueueOptions{})
	h.run()
	h.enqueue("ok", "", jobs.EnqueueOptions{})
	h.runner.Wake()
	recv(t, done)
}

func TestReleaseOrphanedLeases(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	retry := h.enqueue("x", "", jobs.EnqueueOptions{MaxAttempts: 3})
	spent := h.enqueue("x", "", jobs.EnqueueOptions{MaxAttempts: 1})
	live := h.enqueue("x", "", jobs.EnqueueOptions{MaxAttempts: 3})
	past, future := start.Add(-time.Second).UnixMilli(), start.Add(time.Minute).UnixMilli()
	for id, lease := range map[string]int64{retry: past, spent: past, live: future} {
		if _, err := h.db.ExecContext(t.Context(),
			"UPDATE jobs SET state = 'running', attempts = 1, lease_expires_at = ? WHERE id = ?", lease, id); err != nil {
			t.Fatal(err)
		}
	}
	requeued, failed, err := h.runner.ReleaseOrphanedLeases(t.Context())
	if err != nil || requeued != 1 || failed != 1 {
		t.Fatalf("released = %d requeued, %d failed, %v", requeued, failed, err)
	}
	if info := h.get(retry); info.State != jobs.StateQueued || !info.RunAt.Equal(start) || info.LastError != "lease expired" {
		t.Errorf("retry = %+v", info)
	}
	if info := h.get(spent); info.State != jobs.StateFailed {
		t.Errorf("spent = %+v", info)
	}
	if info := h.get(live); info.State != jobs.StateRunning || !info.LeaseUntil.Equal(start.Add(time.Minute)) {
		t.Errorf("live = %+v", info)
	}
	// One event per job, with ID and Kind set: a released one for the
	// requeued job and a failed one for the job whose attempts were spent.
	got := map[jobs.EventType]jobs.Event{}
	for len(h.events) > 0 {
		e := <-h.events
		if _, dup := got[e.Type]; dup {
			t.Errorf("more than one %q event", e.Type)
		}
		got[e.Type] = e
	}
	if e := got[jobs.EventReleased]; e.Job.ID != retry || e.Job.Kind != "x" {
		t.Errorf("released event = %+v", e)
	}
	if e := got[jobs.EventFailed]; e.Job.ID != spent || e.Job.Kind != "x" || e.Err == nil {
		t.Errorf("failed event = %+v", e)
	}
}

func TestLeaseIsTimeoutPlusGrace(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithLeaseGrace(time.Minute))
	inside := make(chan jobs.Info, 1)
	release := make(chan struct{})
	var id string
	h.register("lease", jobs.Spec{Timeout: 4 * time.Minute}, func(ctx context.Context, _ jobs.Job) error {
		info, err := h.runner.Get(ctx, id)
		if err != nil {
			return err
		}
		inside <- info
		<-release
		return nil
	})
	id = h.enqueue("lease", "", jobs.EnqueueOptions{})
	h.run()
	info := recv(t, inside)
	if info.State != jobs.StateRunning || !info.LeaseUntil.Equal(start.Add(5*time.Minute)) {
		t.Errorf("running info = %+v", info)
	}
	close(release)
	h.expect(jobs.EventSucceeded)
}

func TestLostLeaseDiscardsResult(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithConcurrency(1), jobs.WithLeaseGrace(time.Second))
	var calls atomic.Int32
	proceed := make(chan struct{})
	h.register("stall", jobs.Spec{Timeout: time.Minute}, func(ctx context.Context, _ jobs.Job) error {
		if calls.Add(1) > 1 {
			return nil
		}
		// The lease expires while this call is stuck, and another process
		// releases the job.
		h.clock.Advance(2 * time.Minute)
		if _, _, err := h.runner.ReleaseOrphanedLeases(ctx); err != nil {
			return err
		}
		close(proceed)
		return nil
	})
	id := h.enqueue("stall", "", jobs.EnqueueOptions{})
	h.run()
	recv(t, proceed)
	ev := h.expect(jobs.EventLeaseLost)
	if ev.Job.ID != id || ev.Job.Attempt != 1 {
		t.Errorf("lease lost event = %+v", ev)
	}
	// The released job runs again as attempt 2 and this time succeeds.
	h.runner.Wake()
	h.expect(jobs.EventSucceeded)
	if info := h.get(id); info.State != jobs.StateSucceeded || info.Attempt != 2 {
		t.Errorf("info = %+v", info)
	}
}

func TestShutdownWaitsForHandlers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	entered := make(chan struct{})
	finish := make(chan struct{})
	h.register("long", jobs.Spec{}, func(ctx context.Context, _ jobs.Job) error {
		close(entered)
		<-finish
		return ctx.Err() // still alive: shutdown has not timed out
	})
	id := h.enqueue("long", "", jobs.EnqueueOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.runner.Run(ctx) }()
	recv(t, entered)
	cancel()
	h.clock.AwaitTimers(t, 1)
	select {
	case err := <-done:
		t.Fatalf("Run returned %v while a handler was running", err)
	default:
	}
	close(finish)
	if err := recv(t, done); err != nil {
		t.Fatal(err)
	}
	if s := h.get(id).State; s != jobs.StateSucceeded {
		t.Errorf("state = %v, want succeeded", s)
	}
}

func TestShutdownTimeoutCancelsHandlers(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithShutdownTimeout(time.Minute))
	entered := make(chan struct{})
	h.register("stuck", jobs.Spec{}, func(ctx context.Context, _ jobs.Job) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	id := h.enqueue("stuck", "", jobs.EnqueueOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.runner.Run(ctx) }()
	recv(t, entered)
	cancel()
	// Wait for the shutdown timer: the idle poll timer is pending too.
	h.clock.AwaitTimers(t, 2)
	h.clock.Advance(time.Minute)
	if err := recv(t, done); err != nil {
		t.Fatal(err)
	}
	// Interrupted by shutdown: queued again, the attempt not used up.
	info := h.get(id)
	if info.State != jobs.StateQueued || info.Attempt != 0 {
		t.Errorf("info = %+v", info)
	}
}

func TestShutdownTimeoutZeroCancelsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithShutdownTimeout(0))
	entered := make(chan struct{})
	h.register("stuck", jobs.Spec{}, func(ctx context.Context, _ jobs.Job) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	id := h.enqueue("stuck", "", jobs.EnqueueOptions{})
	stop := h.run()
	recv(t, entered)
	stop()
	if info := h.get(id); info.State != jobs.StateQueued || info.Attempt != 0 {
		t.Errorf("info = %+v", info)
	}
}

func TestShutdownCutPermanentErrorFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t, jobs.WithShutdownTimeout(0))
	entered := make(chan struct{})
	h.register("stuck", jobs.Spec{}, func(ctx context.Context, _ jobs.Job) error {
		close(entered)
		<-ctx.Done()
		return jobs.Permanent(errors.New("bad input"))
	})
	id := h.enqueue("stuck", "", jobs.EnqueueOptions{})
	stop := h.run()
	recv(t, entered)
	stop()
	// Not a cancellation: normal handling applies, so it fails at once.
	if info := h.get(id); info.State != jobs.StateFailed || info.Attempt != 1 {
		t.Errorf("info = %+v", info)
	}
}

func TestRunErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if err := h.runner.Run(t.Context()); !errors.Is(err, jobs.ErrNoHandlers) {
		t.Errorf("Run without handlers = %v", err)
	}
	h.register("x", jobs.Spec{}, func(context.Context, jobs.Job) error { return nil })
	h.run()
	h.clock.AwaitTimers(t, 1)
	if err := h.runner.Run(t.Context()); !errors.Is(err, jobs.ErrRunning) {
		t.Errorf("second Run = %v", err)
	}
	err := h.runner.Register("y", jobs.Spec{}, func(context.Context, jobs.Job) error { return nil })
	if !errors.Is(err, jobs.ErrRunning) {
		t.Errorf("Register while running = %v", err)
	}
}

func TestRegisterValidation(t *testing.T) {
	t.Parallel()
	ok := func(context.Context, jobs.Job) error { return nil }
	h := newHarness(t)
	h.register("dup", jobs.Spec{}, ok)
	for name, tc := range map[string]struct {
		kind string
		spec jobs.Spec
		fn   jobs.Handler
		want error
	}{
		"empty kind":        {"", jobs.Spec{}, ok, jobs.ErrInvalidOption},
		"nil handler":       {"a", jobs.Spec{}, nil, jobs.ErrInvalidOption},
		"negative attempts": {"a", jobs.Spec{MaxAttempts: -1}, ok, jobs.ErrInvalidOption},
		"negative timeout":  {"a", jobs.Spec{Timeout: -1}, ok, jobs.ErrInvalidOption},
		"duplicate":         {"dup", jobs.Spec{}, ok, jobs.ErrDuplicateKind},
	} {
		if err := h.runner.Register(tc.kind, tc.spec, tc.fn); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestNewRunnerValidation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tests := []struct {
		name string
		db   bool
		opt  jobs.Option
	}{
		{"nil database", false, nil},
		{"concurrency", true, jobs.WithConcurrency(0)},
		{"poll interval", true, jobs.WithPollInterval(0)},
		{"lease grace", true, jobs.WithLeaseGrace(-time.Second)},
		{"shutdown timeout", true, jobs.WithShutdownTimeout(-time.Second)},
		{"backoff", true, jobs.WithBackoff(backoff.Policy{Jitter: 2})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := h.db
			if !tc.db {
				db = nil
			}
			if _, err := jobs.NewRunner(db, tc.opt); !errors.Is(err, jobs.ErrInvalidOption) {
				t.Errorf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
	if _, err := jobs.NewRunner(h.db, nil, jobs.WithClock(nil), jobs.WithLogger(nil)); err != nil {
		t.Errorf("nil options: %v", err)
	}
}

func TestPurge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.register("ok", jobs.Spec{}, func(context.Context, jobs.Job) error { return nil })
	old := h.enqueue("ok", "", jobs.EnqueueOptions{})
	waiting := h.enqueue("other", "", jobs.EnqueueOptions{})
	stop := h.run()
	h.expect(jobs.EventSucceeded)
	stop()
	h.clock.Advance(48 * time.Hour)
	fresh := h.enqueue("other", "", jobs.EnqueueOptions{MaxAttempts: 1})
	if _, err := h.db.ExecContext(t.Context(), "UPDATE jobs SET state = 'failed', updated_at = ? WHERE id = ?", h.clock.Now().UnixMilli(), fresh); err != nil {
		t.Fatal(err)
	}
	n, err := h.runner.Purge(t.Context(), 24*time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("Purge = %d, %v", n, err)
	}
	if _, err := h.runner.Get(t.Context(), old); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("old job: %v", err)
	}
	h.get(waiting) // queued jobs stay however old
	h.get(fresh)
}

func TestObserverPanicIsRecovered(t *testing.T) {
	t.Parallel()
	db := newHarness(t).db
	var seen atomic.Int32
	obs := jobs.ObserverFunc(func(e jobs.Event) {
		if e.Type == jobs.EventStarted {
			seen.Add(1)
			panic("observer bug")
		}
	})
	done := make(chan struct{})
	r, err := jobs.NewRunner(db, jobs.WithObserver(obs), jobs.WithPollInterval(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register("x", jobs.Spec{}, func(context.Context, jobs.Job) error { close(done); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Enqueue(t.Context(), nil, "x", nil, jobs.EnqueueOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	go func() { finished <- r.Run(ctx) }()
	recv(t, done)
	cancel()
	if err := recv(t, finished); err != nil {
		t.Fatal(err)
	}
	if seen.Load() != 1 {
		t.Errorf("observer calls = %d", seen.Load())
	}
}

func TestGetNotFound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.runner.Get(t.Context(), "job_missing"); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if err := jobs.Install(t.Context(), h.db); err != nil {
		t.Errorf("second Install: %v", err)
	}
	if err := jobs.Install(t.Context(), nil); !errors.Is(err, jobs.ErrInvalidOption) {
		t.Errorf("Install(nil) = %v", err)
	}
}

func TestJobIDsSortByCreation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var ids []string
	for range 20 {
		ids = append(ids, h.enqueue("x", "", jobs.EnqueueOptions{}))
	}
	for i, id := range ids {
		if len(id) != len("job_")+26 || id[:4] != "job_" {
			t.Fatalf("id %q has the wrong shape", id)
		}
		if i > 0 && id <= ids[i-1] {
			t.Errorf("id %d (%s) does not sort after %s", i, id, ids[i-1])
		}
	}
}
