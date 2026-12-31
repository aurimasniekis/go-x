package wsserver_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/wsserver"
)

// switchCheck is a guard check whose answer a test can change.
type switchCheck struct {
	answer atomic.Pointer[error]
	calls  atomic.Int64
	// gate, when set, holds each call until it receives.
	gate    chan struct{}
	running atomic.Int64
}

func (s *switchCheck) check(context.Context) error {
	if s.running.Add(1) != 1 {
		return errors.New("two checks at once")
	}
	defer s.running.Add(-1)
	s.calls.Add(1)
	if s.gate != nil && s.calls.Load() > 1 {
		<-s.gate
	}
	if p := s.answer.Load(); p != nil {
		return *p
	}
	return nil
}

func (s *switchCheck) fail(err error) { s.answer.Store(&err) }

func guarded(e *env, g wsserver.Guard) {
	e.upgrade = func(*http.Request) wsserver.Upgrade {
		return wsserver.Upgrade{Subject: subject(), Protocols: []string{protocol}, Guard: g}
	}
}

func TestGuard(t *testing.T) {
	t.Parallel()

	t.Run("signal", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			var check switchCheck
			signal := make(chan struct{}, 1)
			guarded(e, wsserver.Guard{Check: check.check, Signal: signal, Every: time.Hour})
			c := e.connect()
			defer c.drop()
			signal <- struct{}{}
			synctest.Wait()
			if err := c.conn.Err(); err != nil {
				t.Fatalf("a passing check ended the connection: %v", err)
			}
			check.fail(wsserver.ErrSessionEnded)
			if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("in flight")); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if err := c.conn.TrySend(wsserver.Control, wsserver.Text, []byte("queued")); err != nil {
				t.Fatal(err)
			}
			c.write("input")
			start := time.Now()
			signal <- struct{}{}
			wantCause(t, c.conn, wsserver.ErrSessionEnded)
			if d := time.Since(start); d != 0 {
				t.Errorf("waited %v of fake time", d)
			}
			if _, b, err := c.conn.Read(t.Context()); !errors.Is(err, wsserver.ErrSessionEnded) {
				t.Errorf("Read = %q %v", b, err)
			}
			c.mustRead("in flight")
			c.wantNextClose(1008, "session ended")
		})
	})

	t.Run("interval", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			var check switchCheck
			guarded(e, wsserver.Guard{Check: check.check})
			c := e.connect()
			defer c.drop()
			go c.closeStatus()
			time.Sleep(150 * time.Second)
			if got := check.calls.Load(); got != 3 { // Accept, 1 min, 2 min
				t.Errorf("%d checks", got)
			}
			check.fail(errors.New("database down"))
			wantCause(t, c.conn, wsserver.ErrGuardFailed)
			if !strings.Contains(e.logs.String(), `"msg":"websocket session check failed"`) {
				t.Errorf("the failed check is not logged: %s", e.logs.String())
			}
		})
	})

	t.Run("hanging check", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			var calls atomic.Int64
			guarded(e, wsserver.Guard{Every: time.Second, Check: func(ctx context.Context) error {
				if calls.Add(1) > 1 {
					<-ctx.Done()
				}
				return ctx.Err()
			}})
			c := e.connect()
			defer c.drop()
			start := time.Now()
			c.wantClose(1011, "check failed")
			wantCause(t, c.conn, wsserver.ErrGuardFailed)
			if d := time.Since(start); d != 11*time.Second {
				t.Errorf("ended after %v of fake time", d)
			}
		})
	})

	t.Run("merged signals", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			check := switchCheck{gate: make(chan struct{})}
			signal := make(chan struct{})
			guarded(e, wsserver.Guard{Check: check.check, Signal: signal})
			c := e.connect()
			defer c.drop()
			for range 4 {
				signal <- struct{}{}
			}
			check.gate <- struct{}{}
			check.gate <- struct{}{}
			synctest.Wait()
			if got := check.calls.Load(); got != 3 || c.conn.Err() != nil {
				t.Errorf("%d checks, %v", got, c.conn.Err())
			}
			// A closed channel is ignored.
			close(signal)
			synctest.Wait()
			if got := check.calls.Load(); got != 3 {
				t.Errorf("%d checks after the signal closed", got)
			}
		})
	})

	t.Run("end during a check", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			var calls atomic.Int64
			signal := make(chan struct{}, 1)
			guarded(e, wsserver.Guard{Signal: signal, Check: func(ctx context.Context) error {
				if calls.Add(1) > 1 {
					<-ctx.Done()
				}
				return ctx.Err()
			}})
			c := e.connect()
			signal <- struct{}{}
			synctest.Wait()
			c.drop()
		})
	})
}

// The first check fails closed when it takes too long, whether or not it
// watches its context.
func TestFirstCheckTooLong(t *testing.T) {
	t.Parallel()
	for name, check := range map[string]func(context.Context) error{
		"watches its context": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		"ignores its context": func(context.Context) error { time.Sleep(11 * time.Second); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				tickets := newTickets(t)
				s := newServer(t, tickets)
				c := refusalCase{
					change: func(_ *http.Request, u *wsserver.Upgrade) { u.Guard = wsserver.Guard{Check: check} },
					status: 503, code: "unavailable", err: wsserver.ErrGuardFailed,
				}
				rec, err := accept(t, s, c, upgradeRequest(t, issue(t, tickets, subject())))
				wantRefusal(t, rec, err, c)
			})
		})
	}
}

var errSignedOut = errors.New("signed out")

// withCancel cancels the request's context as a sign-out middleware does.
func withCancel(e *env) <-chan context.CancelCauseFunc {
	cancels := make(chan context.CancelCauseFunc, 1)
	next := e.http.Handler
	e.http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		cancels <- cancel
		next.ServeHTTP(w, r.WithContext(ctx))
	})
	return cancels
}

func TestContextGuard(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cause  error
		want   error
		code   int
		reason string
	}{
		"signed out":   {errSignedOut, wsserver.ErrSessionEnded, 1008, "session ended"},
		"plain cancel": {nil, wsserver.ErrClosed, 1001, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				cancels := withCancel(e)
				guarded(e, wsserver.ContextGuard())
				c := e.connect()
				defer c.drop()
				(<-cancels)(tc.cause)
				c.wantClose(tc.code, tc.reason)
				wantCause(t, c.conn, tc.want)
			})
		})
	}

	t.Run("already ended", func(t *testing.T) {
		t.Parallel()
		tickets := newTickets(t)
		s := newServer(t, tickets)
		for cause, want := range map[error]refusalCase{
			errSignedOut:     {status: 401, code: "unauthenticated", err: wsserver.ErrSessionEnded},
			context.Canceled: {status: 503, code: "unavailable", err: wsserver.ErrGuardFailed},
		} {
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(cause)
			want.change = func(_ *http.Request, u *wsserver.Upgrade) { u.Guard = wsserver.ContextGuard() }
			rec, err := accept(t, s, want, upgradeRequest(t, issue(t, tickets, subject())).WithContext(ctx))
			wantRefusal(t, rec, err, want)
		}
	})

	t.Run("with a check", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			var check switchCheck
			g := wsserver.ContextGuard()
			g.Check, g.Every = check.check, time.Second
			guarded(e, g)
			c := e.connect()
			defer c.drop()
			check.fail(wsserver.ErrSessionEnded)
			c.wantClose(1008, "session ended")
		})
	})
}

func TestSessionRevoke(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		ctx := t.Context()
		m, err := session.NewManager(session.NewMemoryStore(), session.WithRevocations(session.NewRevocations()))
		if err != nil {
			t.Fatal(err)
		}
		token, sess, err := m.Create(ctx, session.CreateInput{UserID: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		watch := m.Watch(sess)
		defer watch.Close()
		guarded(e, wsserver.Guard{Signal: watch.C, Check: func(ctx context.Context) error {
			_, err := m.Validate(ctx, token)
			return err
		}})
		c := e.connect()
		defer c.drop()
		start := time.Now()
		if err := m.Revoke(ctx, token, ""); err != nil {
			t.Fatal(err)
		}
		c.wantClose(1008, "session ended")
		if d := time.Since(start); d != 0 {
			t.Errorf("waited %v of fake time", d)
		}
	})
}

// WithClock drives the connection's timers.
func TestWithClock(t *testing.T) {
	t.Parallel()
	fake := clock.NewFake(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		var check switchCheck
		guarded(e, wsserver.Guard{Check: check.check})
		c := e.connect()
		defer c.drop()
		go c.closeStatus()
		check.fail(wsserver.ErrSessionEnded)
		synctest.Wait()
		fake.Advance(time.Minute)
		wantCause(t, c.conn, wsserver.ErrSessionEnded)
	}, wsserver.WithClock(fake))
}
