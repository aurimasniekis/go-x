package wsserver_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/wsserver"
)

// A sign-in that ends while the queue is being flushed drops the rest of it.
func TestSignOutDuringFlush(t *testing.T) {
	t.Parallel()
	type trigger struct {
		signal chan struct{}
		cancel context.CancelCauseFunc
		check  *switchCheck
	}
	revocations := map[string]func(tr trigger){
		"signal": func(tr trigger) {
			tr.check.fail(wsserver.ErrSessionEnded)
			tr.signal <- struct{}{}
		},
		"failed check": func(tr trigger) {
			tr.check.fail(errors.New("database down"))
			tr.signal <- struct{}{}
		},
		"interval": func(tr trigger) {
			tr.check.fail(wsserver.ErrSessionEnded)
			time.Sleep(time.Second)
		},
		"request context": func(tr trigger) { tr.cancel(errSignedOut) },
	}
	ends := map[string]struct {
		end   func(t *testing.T, e *env, c *wsserver.Conn) error
		code  int
		cause error
	}{
		"Close": {func(t *testing.T, _ *env, c *wsserver.Conn) error {
			t.Helper()
			return c.Close(wsserver.StatusNormal, "")
		}, 1000, wsserver.ErrClosed},
		"drain": {func(t *testing.T, e *env, _ *wsserver.Conn) error {
			t.Helper()
			return e.ws.Shutdown(t.Context())
		}, 1001, wsserver.ErrDraining},
	}
	for endName, end := range ends {
		for name, revoke := range revocations {
			t.Run(endName+"/"+name, func(t *testing.T) {
				t.Parallel()
				run(t, func(t *testing.T, e *env) {
					t.Helper()
					release := make(chan struct{})
					defer close(release)
					e.handle = func(*wsserver.Conn, *http.Request) { <-release }
					cancels := withCancel(e)
					tr := trigger{signal: make(chan struct{}, 1), check: &switchCheck{}}
					g := wsserver.ContextGuard()
					g.Check, g.Signal, g.Every = tr.check.check, tr.signal, time.Hour
					if name == "interval" {
						g.Every = time.Second
					}
					guarded(e, g)
					c := e.connect()
					defer c.drop()
					tr.cancel = <-cancels
					for _, m := range []string{"in flight", "queued"} {
						if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte(m)); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
					}
					ended := make(chan error, 1)
					go func() { ended <- end.end(t, e, c.conn) }()
					synctest.Wait()
					revoke(tr)
					synctest.Wait()
					c.mustRead("in flight")
					c.wantNextClose(end.code, "")
					if err := <-ended; err != nil {
						t.Error(err)
					}
					wantCause(t, c.conn, end.cause)
				})
			})
		}
	}
}

// The guard's check during a flush: one already running is not cut short by
// the flush, and one that hangs past its limit drops the queue.
func TestCheckDuringFlush(t *testing.T) {
	t.Parallel()
	for name, hangs := range map[string]bool{"running when Close starts": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				e.opts = []wsserver.ConnOption{wsserver.WithCloseTimeout(time.Minute)}
				var calls atomic.Int64
				gate := make(chan struct{})
				signal := make(chan struct{}, 1)
				guarded(e, wsserver.Guard{Signal: signal, Every: time.Hour, Check: func(ctx context.Context) error {
					if calls.Add(1) == 1 {
						return nil
					}
					select {
					case <-gate:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}})
				c := e.connect()
				defer c.drop()
				for _, m := range []string{"in flight", "queued"} {
					if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte(m)); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				signal <- struct{}{}
				synctest.Wait()
				closed := make(chan error, 1)
				go func() { closed <- c.conn.Close(wsserver.StatusNormal, "") }()
				synctest.Wait()
				if hangs {
					time.Sleep(11 * time.Second) // past the check's limit
				} else {
					close(gate)
				}
				synctest.Wait()
				c.mustRead("in flight")
				if !hangs {
					c.mustRead("queued")
				}
				c.wantNextClose(1000, "")
				if err := <-closed; err != nil {
					t.Error(err)
				}
				wantCause(t, c.conn, wsserver.ErrClosed)
			})
		})
	}
}

// A request context canceled by a drain is not a sign-out.
func TestDrainingContext(t *testing.T) {
	t.Parallel()
	for name, guard := range map[string]func() wsserver.Guard{
		"context guard": wsserver.ContextGuard,
		"check":         goodGuard,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				cancels := withCancel(e)
				guarded(e, guard())
				c := e.connect()
				defer c.drop()
				if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("last")); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				(<-cancels)(httpserver.ErrDraining)
				synctest.Wait()
				c.mustRead("last")
				c.wantClose(1001, "")
				wantCause(t, c.conn, wsserver.ErrDraining)
			})
		})
	}

	drained := refusalCase{status: 503, code: "unavailable", err: wsserver.ErrDraining}
	for name, guard := range map[string]func(cancel context.CancelCauseFunc) wsserver.Guard{
		"context guard already canceled": func(cancel context.CancelCauseFunc) wsserver.Guard {
			cancel(httpserver.ErrDraining)
			return wsserver.ContextGuard()
		},
		"check already canceled": func(cancel context.CancelCauseFunc) wsserver.Guard {
			cancel(httpserver.ErrDraining)
			return goodGuard()
		},
		"canceled during the check": func(cancel context.CancelCauseFunc) wsserver.Guard {
			return wsserver.Guard{Check: func(ctx context.Context) error {
				cancel(httpserver.ErrDraining)
				return ctx.Err()
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			s := newServer(t, tickets)
			ticket := issue(t, tickets, subject())
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			tc := drained
			tc.change = func(_ *http.Request, u *wsserver.Upgrade) { u.Guard = guard(cancel) }
			rec, err := accept(t, s, tc, upgradeRequest(t, ticket).WithContext(ctx))
			wantRefusal(t, rec, err, tc)
		})
	}
}

// Signal and Every only say when to run Check.
func TestGuardWithoutCheck(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(g *wsserver.Guard){
		"signal": func(g *wsserver.Guard) { g.Signal = make(chan struct{}) },
		"every":  func(g *wsserver.Guard) { g.Every = time.Second },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			s := newServer(t, tickets)
			tc := refusalCase{status: 500, code: "internal_error", err: wsserver.ErrInvalidOption}
			tc.change = func(_ *http.Request, u *wsserver.Upgrade) {
				g := wsserver.ContextGuard()
				change(&g)
				u.Guard = g
			}
			rec, err := accept(t, s, tc, upgradeRequest(t, issue(t, tickets, subject())))
			wantRefusal(t, rec, err, tc)
		})
	}
}
