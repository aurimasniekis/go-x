package mcpclient_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/mcpclient"
	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestToolsAndCall(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	tools, err := p.Tools(t.Context(), "o", srv("files"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	if got := strings.Join(names, ","); got != "bad,big,echo,hold,reject" {
		t.Fatalf("tools = %s", got)
	}
	echo := tools[2]
	if echo.QualifiedName() != "files__echo" || !echo.Usable() || !echo.ReadOnly || echo.Description != "Echo text." || echo.Server != "files" {
		t.Errorf("echo = %+v", echo)
	}
	if !strings.Contains(string(echo.InputSchema), "text") {
		t.Errorf("schema = %s", echo.InputSchema)
	}
	res, err := p.Call(t.Context(), "o", srv("files"), "echo", []byte(`{"text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || res.Text() != "echo:hi" || !strings.Contains(string(res.JSON), "echo:hi") {
		t.Errorf("result = %+v (%q)", res, res.Text())
	}
	if e.dials.Load() != 1 || p.Sessions() != 1 {
		t.Errorf("dials=%d sessions=%d, want one shared session", e.dials.Load(), p.Sessions())
	}
}

func TestToolErrorIsAResult(t *testing.T) {
	t.Parallel()
	p := newEnv(t).pool()
	res, err := p.Call(t.Context(), "o", srv("s"), "bad", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || res.Text() != "it failed" {
		t.Errorf("result = %+v", res)
	}
}

func TestSharedConnect(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gate = make(chan struct{})
	p := e.pool()
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { _, errs[i] = p.Tools(t.Context(), "o", srv("s")) })
	}
	<-e.dialing
	close(e.gate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("caller %d: %v", i, err)
		}
	}
	if got := e.dials.Load(); got != 1 {
		t.Errorf("dials = %d, want 1", got)
	}
}

func TestConnectSurvivesFirstCallerCancel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gate = make(chan struct{})
	p := e.pool()
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, err := p.Tools(ctx, "o", srv("s")); first <- err }()
	<-e.dialing
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller: %v, want context.Canceled", err)
	}
	close(e.gate)
	if _, err := p.Tools(t.Context(), "o", srv("s")); err != nil {
		t.Fatal(err)
	}
	if got := e.dials.Load(); got != 1 {
		t.Errorf("dials = %d, want 1", got)
	}
}

func TestConnectFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		err    error
		kind   error
		absent string
	}{
		{"blocked", fmt.Errorf("dial 10.0.0.1:443: %w", netpolicy.ErrBlockedAddress), mcpclient.ErrDenied, "10.0.0.1"},
		{"scheme", fmt.Errorf("%w: http://10.0.0.1/secret", netpolicy.ErrScheme), mcpclient.ErrDenied, "secret"},
		{"too large", fmt.Errorf("read 10.0.0.1: %w", mcpclient.ErrTooLarge), mcpclient.ErrTooLarge, "10.0.0.1"},
		{"timeout", fmt.Errorf("read 10.0.0.1: %w", context.DeadlineExceeded), mcpclient.ErrTimeout, "10.0.0.1"},
		{"other", errors.New("connection refused 10.0.0.1:443"), mcpclient.ErrUnavailable, "10.0.0.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.dialErr.Store(&tc.err)
			p := e.pool()
			_, err := p.Tools(t.Context(), "o", srv("files"))
			if !errors.Is(err, tc.kind) {
				t.Fatalf("err = %v, want kind %v", err, tc.kind)
			}
			var ce *mcpclient.Error
			if !errors.As(err, &ce) || ce.Server != "files" || strings.Contains(err.Error(), tc.absent) {
				t.Errorf("err = %q is not sanitized (%+v)", err, ce)
			}
			if p.Sessions() != 0 {
				t.Errorf("sessions = %d after a failed connect", p.Sessions())
			}
			// A failed attempt is not cached: the next call dials again.
			e.dialErr.Store(nil)
			if _, err := p.Tools(t.Context(), "o", srv("files")); err != nil {
				t.Fatalf("after recovery: %v", err)
			}
			if e.dials.Load() != 2 {
				t.Errorf("dials = %d, want 2", e.dials.Load())
			}
		})
	}
}

func TestIdleClose(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	if _, err := p.Tools(t.Context(), "o", srv("s")); err != nil {
		t.Fatal(err)
	}
	e.awaitTimers(1)
	e.clk.Advance(testIdle / 2)
	// A call at half time restarts the idle period.
	if _, err := p.Call(t.Context(), "o", srv("s"), "echo", nil); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(testIdle / 2) // the first timer fires, the session is not idle yet
	e.awaitTimers(1)
	if p.Sessions() != 1 {
		t.Fatalf("sessions = %d, want the session kept", p.Sessions())
	}
	e.clk.Advance(testIdle / 2)
	e.awaitClosed(1)
	if p.Sessions() != 0 {
		t.Errorf("sessions = %d after idle close", p.Sessions())
	}
	// The next call opens a new session.
	if _, err := p.Tools(t.Context(), "o", srv("s")); err != nil {
		t.Fatal(err)
	}
	if e.dials.Load() != 2 {
		t.Errorf("dials = %d, want 2", e.dials.Load())
	}
}

func TestIdleCloseWaitsForCalls(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	done := make(chan error, 1)
	go func() { _, err := p.Call(t.Context(), "o", srv("s"), "hold", nil); done <- err }()
	<-e.entered
	e.awaitTimers(1)
	e.clk.Advance(2 * testIdle)
	e.awaitTimers(1) // re-armed because a call is in flight
	if p.Sessions() != 1 {
		t.Fatalf("sessions = %d, want the busy session kept", p.Sessions())
	}
	close(e.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(testIdle)
	e.awaitClosed(1)
}

func TestSlots(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool(mcpclient.WithPerServer(1))
	s := srv("s")
	done := make(chan error, 1)
	go func() { _, err := p.Call(t.Context(), "a", s, "hold", nil); done <- err }()
	<-e.entered

	// Another owner of the same server still needs the slot.
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	if _, err := p.Call(expired, "b", s, "echo", nil); !errors.Is(err, mcpclient.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	// A different server has its own slots.
	if _, err := p.Call(t.Context(), "b", srv("other"), "echo", nil); err != nil {
		t.Fatalf("other server: %v", err)
	}
	canceled, cancel2 := context.WithCancel(t.Context())
	cancel2()
	if _, err := p.Call(canceled, "b", s, "echo", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	close(e.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(t.Context(), "b", s, "echo", nil); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestSlotsPerServerOverride(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool(mcpclient.WithPerServer(1))
	s := srv("s")
	s.MaxConcurrent = 2
	for range 2 {
		go func() { _, _ = p.Call(t.Context(), "a", s, "hold", nil) }()
	}
	<-e.entered
	<-e.entered // two calls in flight although the pool default is one
	close(e.release)
}

func TestMaxSessionsAndCloseWhere(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool(mcpclient.WithMaxSessions(1))
	if _, err := p.Tools(t.Context(), "a", srv("s")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Tools(t.Context(), "b", srv("s")); !errors.Is(err, mcpclient.ErrTooManySessions) {
		t.Fatalf("err = %v, want ErrTooManySessions", err)
	}
	p.CloseWhere(func(k mcpclient.Key) bool { return k.Owner == "b" })
	if p.Sessions() != 1 {
		t.Fatalf("sessions = %d, want a's session kept", p.Sessions())
	}
	p.CloseWhere(func(k mcpclient.Key) bool { return k == mcpclient.Key{Owner: "a", Server: "s"} })
	e.awaitClosed(1)
	if _, err := p.Tools(t.Context(), "b", srv("s")); err != nil {
		t.Fatal(err)
	}
}

func TestResultCap(t *testing.T) {
	t.Parallel()
	p := newEnv(t).pool(mcpclient.WithMaxResult(1000))
	if _, err := p.Call(t.Context(), "o", srv("s"), "big", nil); !errors.Is(err, mcpclient.ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, err := p.Call(t.Context(), "o", srv("s"), "echo", nil); err != nil {
		t.Fatalf("small result: %v", err)
	}
	roomy := srv("s")
	roomy.MaxResult = 1 << 20
	res, err := p.Call(t.Context(), "o", roomy, "big", nil)
	if err != nil || len(res.Text()) != 5000 {
		t.Fatalf("per-server limit: %v", err)
	}
}

func TestToolListCap(t *testing.T) {
	t.Parallel()
	p := newEnv(t).pool(mcpclient.WithMaxTools(2))
	tools, err := p.Tools(t.Context(), "o", srv("s"))
	if err != nil || len(tools) != 2 {
		t.Fatalf("tools = %d, err = %v, want 2", len(tools), err)
	}
}

func TestRevisionReopens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	s := srv("s")
	s.Revision = "1"
	if _, err := p.Tools(t.Context(), "o", s); err != nil {
		t.Fatal(err)
	}
	s.Revision = "2"
	if _, err := p.Tools(t.Context(), "o", s); err != nil {
		t.Fatal(err)
	}
	e.awaitClosed(1)
	if e.dials.Load() != 2 || p.Sessions() != 1 {
		t.Errorf("dials=%d sessions=%d, want 2 and 1", e.dials.Load(), p.Sessions())
	}
}

func TestCallErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tool   string
		args   string
		kind   error
		absent string
	}{
		{"unknown tool", "nope", "", mcpclient.ErrUnknownTool, ""},
		{"bad json", "echo", "{", mcpclient.ErrInvalidArguments, ""},
		{"huge arguments", "echo", `{"text":"` + strings.Repeat("x", mcpclient.MaxArgumentsBytes) + `"}`, mcpclient.ErrInvalidArguments, ""},
		{"upstream rejects", "reject", "", mcpclient.ErrRejected, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			p := e.pool()
			_, err := p.Call(t.Context(), "o", srv("s"), tc.tool, []byte(tc.args))
			if !errors.Is(err, tc.kind) {
				t.Fatalf("err = %v, want %v", err, tc.kind)
			}
		})
	}
}

func TestRejectedKeepsSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	for range 2 {
		if _, err := p.Call(t.Context(), "o", srv("s"), "reject", nil); !errors.Is(err, mcpclient.ErrRejected) {
			t.Fatalf("err = %v", err)
		}
	}
	if e.dials.Load() != 1 {
		t.Errorf("dials = %d: an answered error must not drop the session", e.dials.Load())
	}
}

func TestBrokenSessionIsReplaced(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	if _, err := p.Tools(t.Context(), "o", srv("s")); err != nil {
		t.Fatal(err)
	}
	if err := e.last.Load().Close(); err != nil {
		t.Logf("server close: %v", err)
	}
	e.awaitClosed(1)
	_, err := p.Call(t.Context(), "o", srv("s"), "echo", []byte(`{"text":"x"}`))
	if !errors.Is(err, mcpclient.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if p.Sessions() != 0 {
		t.Errorf("sessions = %d, want the broken session dropped", p.Sessions())
	}
	if _, err := p.Call(t.Context(), "o", srv("s"), "echo", nil); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if e.dials.Load() != 2 {
		t.Errorf("dials = %d, want 2", e.dials.Load())
	}
}

func TestClose(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	for _, o := range []string{"a", "b"} {
		if _, err := p.Tools(t.Context(), o, srv("s")); err != nil {
			t.Fatal(err)
		}
	}
	p.Close()
	p.Close()
	e.awaitClosed(2)
	if _, err := p.Tools(t.Context(), "a", srv("s")); !errors.Is(err, mcpclient.ErrClosed) {
		t.Errorf("Tools after Close: %v", err)
	}
	if _, err := p.Call(t.Context(), "a", srv("s"), "echo", nil); !errors.Is(err, mcpclient.ErrClosed) {
		t.Errorf("Call after Close: %v", err)
	}
}

func TestInvalidServer(t *testing.T) {
	t.Parallel()
	p := newEnv(t).pool()
	if _, err := p.Tools(t.Context(), "o", mcpclient.Server{}); !errors.Is(err, mcpclient.ErrInvalidServer) {
		t.Errorf("Tools: %v", err)
	}
	if _, err := p.Call(t.Context(), "o", mcpclient.Server{}, "x", nil); !errors.Is(err, mcpclient.ErrInvalidServer) {
		t.Errorf("Call: %v", err)
	}
}

func TestNewPoolOptions(t *testing.T) {
	t.Parallel()
	dial := newEnv(t).dial
	tests := []struct {
		name string
		dial mcpclient.Dial
		opts []mcpclient.PoolOption
	}{
		{"nil dial", nil, nil},
		{"idle", dial, []mcpclient.PoolOption{mcpclient.WithIdleTimeout(0)}},
		{"sessions", dial, []mcpclient.PoolOption{mcpclient.WithMaxSessions(-1)}},
		{"per server", dial, []mcpclient.PoolOption{mcpclient.WithPerServer(0)}},
		{"result", dial, []mcpclient.PoolOption{mcpclient.WithMaxResult(0)}},
		{"tools", dial, []mcpclient.PoolOption{mcpclient.WithMaxTools(0)}},
		{"call timeout", dial, []mcpclient.PoolOption{mcpclient.WithCallTimeout(0)}},
		{"connect timeout", dial, []mcpclient.PoolOption{mcpclient.WithConnectTimeout(0)}},
		{"nil clock", dial, []mcpclient.PoolOption{mcpclient.WithClock(nil)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := mcpclient.NewPool(tc.dial, tc.opts...); !errors.Is(err, mcpclient.ErrInvalidOption) {
				t.Errorf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
	if _, err := mcpclient.NewPool(dial, mcpclient.WithClientInfo("x", "1"), mcpclient.WithLogger(nil)); err != nil {
		t.Errorf("valid options: %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool(mcpclient.WithPerServer(3))
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			owner := fmt.Sprintf("o%d", i%3)
			for range 5 {
				if _, err := p.Call(t.Context(), owner, srv("s"), "echo", []byte(`{"text":"x"}`)); err != nil {
					t.Errorf("call: %v", err)
				}
				if i%4 == 0 {
					p.CloseWhere(func(k mcpclient.Key) bool { return k.Owner == owner })
				}
			}
		})
	}
	wg.Wait()
}
