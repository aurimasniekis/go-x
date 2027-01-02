package workload_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// The automatic revocation is repeated until it succeeds, and RevokeError
// tells that it has not.
func TestAutomaticRevocationIsRepeated(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.access.onRevoke(func(context.Context) error { return errStep })
		w := start(t, e.runner(t), spec())
		if err := w.RevokeError(); err != nil {
			t.Errorf("RevokeError while it runs = %v", err)
		}
		if err := e.platform.Exit(w.ID(), w.Generation(), 0); err != nil {
			t.Fatal(err)
		}
		// No logger, no call: attempts go on for a day.
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if n := e.events.count("revoke"); n < 1000 || n > 2000 {
			t.Errorf("%d attempts in a day", n)
		}
		if err := w.RevokeError(); !errors.Is(err, workload.ErrRevoke) || !errors.Is(err, errStep) {
			t.Errorf("RevokeError = %v", err)
		}
		e.access.onRevoke(nil)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if err := w.RevokeError(); err != nil {
			t.Errorf("RevokeError = %v", err)
		}
		n := e.events.count("revoke")
		time.Sleep(time.Hour)
		synctest.Wait()
		if e.events.count("revoke") != n {
			t.Error("it went on after it succeeded")
		}
		if err := w.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

func TestCloseTakesOverTheRevocation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.access.onRevoke(func(context.Context) error { return errStep })
		w := start(t, e.runner(t), spec())
		if err := e.platform.Break(w.ID(), w.Generation()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if err := w.Close(t.Context()); !errors.Is(err, workload.ErrRevoke) {
			t.Fatalf("Close = %v", err)
		}
		n := e.events.count("revoke")
		time.Sleep(time.Hour)
		synctest.Wait()
		if got := e.events.count("revoke"); got != n {
			t.Errorf("%d attempts after Close", got-n)
		}
		e.nothingLeft(t)
	})
}

// With a store that hangs and any number of callers, Close starts removing
// after one revoke timeout.
func TestCloseIsBounded(t *testing.T) {
	t.Parallel()
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	tests := []struct {
		name    string
		revokes int // callers of Revoke
		closes  int
		exit    bool
	}{
		{"alone", 0, 1, false},
		{"after eight callers of Revoke", 8, 1, false},
		{"several callers of Close", 0, 4, false},
		{"after an exit", 0, 1, true},
		{"after an exit and callers", 3, 2, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				e.access.onRevoke(hang)
				var removing sync.Once
				var removedAfter time.Duration
				before := time.Now()
				e.platform.removed = func() error {
					removing.Do(func() { removedAfter = time.Since(before) })
					return nil
				}
				w := start(t, e.runner(t), spec())
				if tt.exit {
					if err := e.platform.Exit(w.ID(), w.Generation(), 0); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				var wg sync.WaitGroup
				for range tt.revokes {
					wg.Go(func() {
						if err := w.Revoke(t.Context()); !errors.Is(err, workload.ErrRevoke) {
							t.Errorf("Revoke = %v", err)
						}
					})
				}
				synctest.Wait()
				for range tt.closes {
					wg.Go(func() {
						if err := w.Close(t.Context()); !errors.Is(err, workload.ErrRevoke) {
							t.Errorf("Close = %v", err)
						}
					})
				}
				wg.Wait()
				if d := time.Since(before); d != workload.DefaultRevokeTimeout || removedAfter != d {
					t.Errorf("removed after %v, done after %v", removedAfter, d)
				}
				if n := e.events.count("revoke"); n != 1 {
					t.Errorf("%d attempts", n)
				}
			})
		})
	}
}

func TestAccessGetsIDAndGeneration(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.runner(t)
	w := start(t, r, spec())
	if got := e.access.starts[0]; got.Spec.ID != w.ID() || got.Generation != w.Generation() || got.Generation == 0 {
		t.Errorf("Access got %q %d, the workload is %v", got.Spec.ID, got.Generation, w)
	}
}

// A Start that is printed or logged leaves out the values of Env.
func TestStartHidesEnv(t *testing.T) {
	t.Parallel()
	s := workload.Start{Spec: spec(), Generation: 7}
	s.Spec.Env = map[string]string{"NAME": "value-nobody-may-see"}
	var text, encoded bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("start", "start", s)
	slog.New(slog.NewJSONHandler(&encoded, nil)).Info("start", "start", s)
	for _, got := range []string{fmt.Sprint(s), fmt.Sprintf("%+v %#v", s, &s), text.String(), encoded.String()} {
		if strings.Contains(got, "value-nobody-may-see") || !strings.Contains(got, "7") {
			t.Errorf("got %s", got)
		}
	}
}

// A failed start has no handle: its error and the log name it.
func TestFailedStartIsNamed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.platform.started = func() error { return errStep }
	e.access.onRevoke(func(context.Context) error { return errStep })
	var logs bytes.Buffer
	_, err := e.runner(t, workload.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil)))).Start(t.Context(), spec())
	s := e.access.starts[0]
	want := fmt.Sprintf("workload %q generation %d", s.Spec.ID, s.Generation)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want %s", err, want)
	}
	if !strings.Contains(logs.String(), "the cleanup of a start failed") {
		t.Errorf("logs = %s", logs.String())
	}
	for _, want := range []string{s.Spec.ID, strconv.FormatInt(s.Generation, 10)} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs = %s, want %s", logs.String(), want)
		}
	}
}

// flaky is an instance whose Wait says nothing at first.
type flaky struct {
	isolation.Instance
	mu    sync.Mutex
	fails int
}

func (f *flaky) Wait(ctx context.Context) (int, error) {
	f.mu.Lock()
	f.fails--
	fail := f.fails >= 0
	f.mu.Unlock()
	if fail {
		return 0, errStep
	}
	return f.Instance.Wait(ctx)
}

func TestWaitIsAskedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.platform.wrap = func(in isolation.Instance) isolation.Instance { return &flaky{Instance: in, fails: 3} }
		w := start(t, e.runner(t), spec())
		time.Sleep(time.Minute)
		if n := e.events.count("revoke"); n != 0 {
			t.Fatalf("%d revocations while it runs", n)
		}
		if err := e.platform.Exit(w.ID(), w.Generation(), 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if n := e.events.count("revoke"); n != 1 {
			t.Errorf("%d revocations", n)
		}
	})
}

// halfBroken is a broken instance that says so in one way only.
type halfBroken struct {
	isolation.Instance
	broken chan struct{} // closed: Broken says it
	failed chan struct{} // closed: Wait says it
}

func (h *halfBroken) Broken() <-chan struct{} { return h.broken }

func (h *halfBroken) Wait(ctx context.Context) (int, error) {
	select {
	case <-h.failed:
		return 0, fmt.Errorf("gone: %w", isolation.ErrBroken)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestEitherSignOfBrokenRevokes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Broken", "Wait"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				h := &halfBroken{broken: make(chan struct{}), failed: make(chan struct{})}
				e.platform.wrap = func(in isolation.Instance) isolation.Instance {
					h.Instance = in
					return h
				}
				start(t, e.runner(t), spec())
				synctest.Wait()
				if name == "Broken" {
					close(h.broken)
				} else {
					close(h.failed)
				}
				synctest.Wait()
				if n := e.events.count("revoke"); n != 1 {
					t.Errorf("%d revocations", n)
				}
			})
		})
	}
}

// What is swept after a Prepare that panicked is that start and nothing else.
func TestPanicInPrepareSweepsOnlyThatStart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	at := func(ms int64) *workload.Runner {
		return e.runner(t, workload.WithClock(func() time.Time { return time.UnixMilli(ms) }))
	}
	named := func(r *workload.Runner, id string) *workload.Workload {
		return start(t, r, workload.Spec{ID: id, Image: isolationtest.FakeImage})
	}
	others := []*workload.Workload{
		named(at(1000), "other"), // another ID, the same generation
		named(at(2000), "same"),  // the same ID, another generation
		named(at(3000), "third"), // neither
	}
	e.platform.prepared = func() error { panic(errStep) }
	_, panicked, _ := startRecovering(t.Context(), at(1000), workload.Spec{ID: "same", Image: isolationtest.FakeImage})
	if panicked == nil {
		t.Fatal("no panic")
	}
	for _, w := range others {
		if state, err := e.platform.Workload(t.Context(), w.ID(), w.Generation()); err != nil || !state.Running {
			t.Errorf("%v = %+v, %v", w, state, err)
		}
	}
	if state, err := e.platform.Workload(t.Context(), "same", 1000); err == nil && state.Running {
		t.Errorf("the failed start is left: %+v", state)
	}
	objects, err := e.platform.Objects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objects {
		if o.ID == "same" && o.Generation == 1000 {
			t.Errorf("left: %v", o)
		}
	}
}

// A token in an error of the Access or the platform is cut out, at each place.
func TestErrorsAreScrubbed(t *testing.T) {
	t.Parallel()
	quote := func() error { return fmt.Errorf("refused token %s", testToken) }
	tests := []struct {
		name string
		set  func(e *env)
	}{
		{"grant", func(e *env) { e.access.before = quote }},
		{"prepare", func(e *env) { e.platform.prepared = quote }},
		{"start", func(e *env) { e.platform.started = quote }},
		{"cleanup", func(e *env) {
			e.platform.wrap = func(in isolation.Instance) isolation.Instance { return failing{in, quote} }
		}},
		{"removal in Close", func(e *env) { e.platform.removed = quote }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.set(e)
			var logs bytes.Buffer
			w, err := e.runner(t, workload.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil)))).Start(t.Context(), spec())
			if err == nil {
				err = w.Close(t.Context())
			}
			if err == nil || !strings.Contains(err.Error(), "refused token [redacted]") {
				t.Errorf("error = %v", err)
			}
			if text := fmt.Sprintf("%v %+v %#v %s", err, err, err, logs.String()); strings.Contains(text, testToken) {
				t.Errorf("the token is in %s", text)
			}
		})
	}
}

// failing is an instance that neither starts nor goes away quietly.
type failing struct {
	isolation.Instance
	quote func() error
}

func (f failing) Start(context.Context) error { return errStep }

func (f failing) Close(ctx context.Context) error {
	_ = f.Instance.Close(ctx)
	return f.quote()
}

func TestFailedPreflightIsNotRemembered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fail := true
	e.platform.validate = func() error {
		if fail {
			return errStep
		}
		return nil
	}
	r := e.runner(t)
	if _, err := r.Start(t.Context(), spec()); !errors.Is(err, errStep) {
		t.Fatalf("Start = %v", err)
	}
	fail = false
	start(t, r, spec())
	if got := e.platform.validations(); got != 2 {
		t.Errorf("%d preflights, want 2", got)
	}
}

// stuck is an instance that neither starts nor can be removed.
type stuck struct{ isolation.Instance }

func (stuck) Start(context.Context) error { return errStep }

func (stuck) Close(context.Context) error { return errStep }

// What a failed start could not remove, Sweep of the same Runner removes.
func TestFailedStartCanBeSwept(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.platform.wrap = func(in isolation.Instance) isolation.Instance { return stuck{in} }
	r := e.runner(t)
	if _, err := r.Start(t.Context(), spec()); !errors.Is(err, errStep) {
		t.Fatalf("Start = %v", err)
	}
	if n, err := r.Sweep(t.Context(), func(string, int64) bool { return false }); n != 1 || err != nil {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	e.nothingLeft(t)
}

func TestCleanupOutlivesTheContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.platform.strictClose = true
	ctx, cancel := context.WithCancel(t.Context())
	e.platform.wrap = func(in isolation.Instance) isolation.Instance {
		cancel()
		return in
	}
	if _, err := e.runner(t).Start(ctx, spec()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start = %v", err)
	}
	e.nothingLeft(t)
}

// The Access may keep or change what it gets.
func TestAccessGetsACopy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	waived := isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: "reason"}}
	r, err := workload.New(e.platform, e.binaries, accessFunc(func(ctx context.Context, start workload.Start) (workload.Grant, error) {
		s := start.Spec
		s.Labels["team"], s.Env["MODE"] = "changed", "changed"
		s.Command[0], s.Policies[0] = "changed", "changed"
		s.Isolation.Require[0] = "changed"
		delete(s.Isolation.Profile.Waive, isolation.NoHost)
		return e.access.Grant(ctx, workload.Start{})
	}), workload.WithProfile(waived))
	if err != nil {
		t.Fatal(err)
	}
	s := spec()
	s.Labels, s.Env = map[string]string{"team": "a"}, map[string]string{"MODE": "a"}
	s.Command, s.Policies = []string{"run"}, []string{"registry"}
	s.Isolation.Require = []isolation.Guarantee{isolation.NoRouting}
	s.Isolation.Profile.Waive = maps.Clone(waived.Waive)
	start(t, r, s)
	l := e.platform.launch(t)
	if l.Env["MODE"] != "a" || !slices.Equal(l.Command, []string{"run"}) || len(l.Profile.Waive) != 1 {
		t.Errorf("launch = %v %v %v", l.Env, l.Command, l.Profile.Waive)
	}
	if s.Labels["team"] != "a" || s.Policies[0] != "registry" || s.Isolation.Require[0] != isolation.NoRouting ||
		len(s.Isolation.Profile.Waive) != 1 {
		t.Errorf("the caller's spec changed: %+v %+v", s.Labels, s.Isolation)
	}
}

// A Close that joined an attempt which was under way and failed makes one of
// its own, in the time left of its wait. Revoke shares the failure.
func TestCloseAfterAFailingAttempt(t *testing.T) {
	t.Parallel()
	const timeout = workload.DefaultRevokeTimeout
	fails := func(context.Context) error { time.Sleep(time.Second); return errStep }
	hangs := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	works := func(context.Context) error { return nil }
	tests := []struct {
		name        string
		first, then func(context.Context) error
		wait        time.Duration // from the exit to the call
		revoke      bool          // call Revoke instead of Close
		err         error
		took        time.Duration
		attempts    int
	}{
		{"then works", fails, works, 0, false, nil, time.Second, 2},
		{"then fails", fails, fails, 0, false, errStep, 2 * time.Second, 2},
		{"then hangs", fails, hangs, 0, false, workload.ErrRevoke, timeout, 2},
		{"joined late", hangs, works, timeout - time.Second, false, nil, time.Second, 2},
		{"both hang", hangs, hangs, timeout - time.Second, false, workload.ErrRevoke, timeout, 2},
		{"Revoke", fails, works, 0, true, errStep, time.Second, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				w := start(t, e.runner(t), spec())
				e.access.onRevoke(func(ctx context.Context) error {
					if e.events.count("revoke") == 1 {
						return tt.first(ctx)
					}
					return tt.then(ctx)
				})
				if err := e.platform.Exit(w.ID(), w.Generation(), 0); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				time.Sleep(tt.wait)
				end := w.Close
				if tt.revoke {
					end = w.Revoke
				}
				before := time.Now()
				err := end(t.Context())
				took := time.Since(before)
				if !errors.Is(err, tt.err) || took != tt.took {
					t.Errorf("= %v after %v, want %v after %v", err, took, tt.err, tt.took)
				}
				if n := e.events.count("revoke"); n != tt.attempts {
					t.Errorf("%d attempts, want %d", n, tt.attempts)
				}
				e.access.onRevoke(nil)
			})
		})
	}
}

// A Close that starts the attempt itself makes only that one.
func TestCloseAttemptsOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := start(t, e.runner(t), spec())
	e.access.onRevoke(func(context.Context) error { return errStep })
	if err := w.Close(t.Context()); !errors.Is(err, errStep) {
		t.Errorf("Close = %v", err)
	}
	if n := e.events.count("revoke"); n != 1 {
		t.Errorf("%d attempts", n)
	}
	e.access.onRevoke(nil)
}

// Ending cancels the renewal under way. What it issued all the same is revoked,
// although its context, also that of the platform, has ended.
func TestEndingCancelsRenewals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		source, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.access.grant.Expires = time.Now().Add(time.Hour)
		e.access.grant.Renew = func(ctx context.Context) (string, time.Time, error) {
			<-ctx.Done()
			// It returns after the attempt that ending made, and the
			// platform has given up by then.
			time.Sleep(time.Second)
			cancel()
			return "late", time.Now().Add(time.Hour), nil
		}
		w := start(t, e.runner(t), spec())
		token := e.platform.launch(t).GatewayToken
		go func() { _, _, _ = token(source) }()
		synctest.Wait()
		e.access.onRevoke(func(ctx context.Context) error { return ctx.Err() })
		before := time.Now()
		if err := w.Close(t.Context()); err != nil {
			t.Errorf("Close = %v", err)
		}
		if d := time.Since(before); d != time.Second {
			t.Errorf("Close took %v", d)
		}
		if n := e.events.count("revoke"); n != 2 {
			t.Errorf("%d attempts", n)
		}
	})
}

// Close does not wait for a renewal that only the watcher still waits for.
func TestCloseStopsTheWatcherWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		renewals := []chan struct{}{make(chan struct{}), make(chan struct{})}
		next := make(chan chan struct{}, 2)
		for _, c := range renewals {
			next <- c
		}
		e.access.grant.Expires = time.Now().Add(time.Hour)
		e.access.grant.Renew = func(context.Context) (string, time.Time, error) {
			<-<-next
			return "late", time.Now().Add(time.Hour), nil
		}
		w := start(t, e.runner(t), spec())
		source := e.platform.launch(t).GatewayToken
		for range 2 {
			go func() { _, _, _ = source(context.Background()) }()
		}
		synctest.Wait()
		// The exit revokes, and the watcher waits for both renewals.
		if err := e.platform.Exit(w.ID(), w.Generation(), 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		// One returns, and the attempt for it fails after a second.
		e.access.onRevoke(func(context.Context) error { time.Sleep(time.Second); return errStep })
		close(renewals[0])
		synctest.Wait()
		before := time.Now()
		if err := w.Close(t.Context()); !errors.Is(err, workload.ErrRevoke) {
			t.Errorf("Close = %v", err)
		}
		// That attempt, and one of Close's own.
		if d := time.Since(before); d != 2*time.Second {
			t.Errorf("Close took %v", d)
		}
		e.access.onRevoke(nil)
		close(renewals[1])
		synctest.Wait()
		if err := w.RevokeError(); err != nil {
			t.Errorf("RevokeError = %v", err)
		}
	})
}

// Close keeps the workload from Sweep until its revocation was attempted.
func TestSweepDuringClose(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.runner(t)
	w := start(t, r, spec())
	e.access.onRevoke(func(ctx context.Context) error {
		n, err := r.Sweep(ctx, func(string, int64) bool { return false })
		if n != 0 || err != nil {
			t.Errorf("Sweep while revoking = %d, %v", n, err)
		}
		return nil
	})
	if err := w.Close(t.Context()); err != nil {
		t.Errorf("Close = %v", err)
	}
	if n := e.events.count("revoke"); n != 1 {
		t.Errorf("%d attempts", n)
	}
}
