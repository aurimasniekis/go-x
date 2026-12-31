package wsserver_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/wsserver"
)

// secretValue is what the panics of these tests carry; it must not be logged.
const secretValue = "s3cret-panic-value"

// once panics the first time it is called.
type once struct{ done atomic.Bool }

func (o *once) panicFirst() {
	if o.done.CompareAndSwap(false, true) {
		panic(secretValue)
	}
}

type panickingStore struct {
	wsserver.TicketStore
	once once
}

func (s *panickingStore) Take(ctx context.Context, d [32]byte) (wsserver.TicketRecord, error) {
	s.once.panicFirst()
	return s.TicketStore.Take(ctx, d)
}

type panickingConn struct {
	net.Conn
	once *once
}

func (c panickingConn) SetWriteBuffer(int) error {
	c.once.panicFirst()
	return nil
}

// catchPanics reports the panics that leave the handler and lets them go on.
func catchPanics(e *env) <-chan any {
	panics := make(chan any, 8)
	next := e.http.Handler
	e.http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				panics <- v
				panic(v)
			}
		}()
		next.ServeHTTP(w, r)
	})
	return panics
}

// A panic in code that Accept calls goes on, and costs no place in the limits.
func TestAcceptPanic(t *testing.T) {
	t.Parallel()
	var writer once
	for name, tc := range map[string]struct {
		setup  func(t *testing.T, e *env)
		ticket func(e *env) string
		opts   []wsserver.ServerOption
	}{
		"first check": {setup: func(_ *testing.T, e *env) {
			var first once
			guarded(e, wsserver.Guard{Check: func(context.Context) error {
				first.panicFirst()
				return nil
			}})
		}},
		"ticket store": {setup: func(t *testing.T, e *env) {
			t.Helper()
			store := &panickingStore{TicketStore: wsserver.NewMemoryTicketStore(time.Now)}
			var err error
			if e.tickets, err = wsserver.NewTickets(wsserver.WithTicketStore(store)); err != nil {
				t.Fatal(err)
			}
			if e.ws, err = wsserver.New(origin, e.tickets,
				wsserver.WithMaxConns(1), wsserver.WithMaxConnsPerUser(1)); err != nil {
				t.Fatal(err)
			}
		}},
		"error writer": {
			ticket: func(*env) string { return "ticket.unknown" },
			opts: []wsserver.ServerOption{wsserver.WithErrorWriter(
				func(http.ResponseWriter, *http.Request, error) { writer.panicFirst() })},
		},
		"after the hijack": {setup: func(_ *testing.T, e *env) {
			var first once
			e.ln.wrap = func(c net.Conn) net.Conn { return panickingConn{c, &first} }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := append([]wsserver.ServerOption{wsserver.WithMaxConns(1), wsserver.WithMaxConnsPerUser(1)}, tc.opts...)
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				if tc.setup != nil {
					tc.setup(t, e)
				}
				panics := catchPanics(e)
				ticket := ""
				if tc.ticket != nil {
					ticket = tc.ticket(e)
				} else {
					ticket = e.ticket(subject())
				}
				ws, resp, err := websocket.Dial(t.Context(), "ws://app.example.com/socket/42", &websocket.DialOptions{
					HTTPClient:   e.ln.client(),
					HTTPHeader:   http.Header{"Origin": {origin}},
					Subprotocols: []string{protocol, ticket},
				})
				if err == nil {
					// The upgrade was answered: the connection must be closed.
					if _, _, err = ws.Read(t.Context()); err == nil {
						t.Fatal("the connection is open")
					}
				} else if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				if v := <-panics; v != secretValue {
					t.Errorf("panic = %v", v)
				}

				c := e.connect()
				defer c.drop()
				go c.closeStatus()
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				if err := e.ws.Shutdown(ctx); err != nil {
					t.Errorf("Shutdown = %v", err)
				}
			}, opts...)
		})
	}
}

// panickingHandler panics on the first record with the message msg.
type panickingHandler struct {
	slog.Handler
	msg  string
	once *once
}

func (h panickingHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.once.panicFirst()
	}
	return h.Handler.Handle(ctx, r)
}

// A panic after the connection is registered leaves nothing that Shutdown
// would still find.
func TestAcceptPanicWhileShuttingDown(t *testing.T) {
	t.Parallel()
	logger := slog.New(panickingHandler{
		// Enabled, which slog.DiscardHandler never is.
		Handler: slog.NewJSONHandler(io.Discard, nil), //nolint:sloglint // see above
		msg:     "websocket close status refused, using the default",
		once:    &once{},
	})
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		var asked atomic.Int64
		e.opts = []wsserver.ConnOption{wsserver.WithCloseStatus(func(error) (wsserver.StatusCode, string, bool) {
			asked.Add(1)
			return 1, "", true // refused, which is logged
		})}
		shut := make(chan error, 1)
		guarded(e, wsserver.Guard{Check: func(context.Context) error {
			go func() { shut <- e.ws.Shutdown(context.WithoutCancel(t.Context())) }() //nolint:contextcheck // outlives the check
			synctest.Wait()
			return nil
		}})
		panics := catchPanics(e)
		ws, _, err := websocket.Dial(t.Context(), "ws://app.example.com/socket/42", &websocket.DialOptions{ //nolint:bodyclose // the library leaves no body to close
			HTTPClient:   e.ln.client(),
			HTTPHeader:   http.Header{"Origin": {origin}},
			Subprotocols: []string{protocol, e.ticket(subject())},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := ws.Read(t.Context()); err == nil {
			t.Error("the connection is open")
		}
		<-panics
		if err := <-shut; err != nil {
			t.Error(err)
		}
		if err := e.ws.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		if got := asked.Load(); got != 1 {
			t.Errorf("close status asked %d times", got)
		}
	}, wsserver.WithLogger(logger))
}

// A later check that panics or never returns ends its connection only.
func TestCheckPanic(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail      func()
		panicType string
	}{
		"panic":        {func() { panic(errors.New(secretValue)) }, "*errors.errorString"},
		"panic(nil)":   {func() { panic(nil) }, "*runtime.PanicNilError"}, //nolint:govet // the case under test
		"Goexit":       {runtime.Goexit, ""},
		"string panic": {func() { panic(secretValue) }, "string"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				var calls atomic.Int64
				signal := make(chan struct{}, 1)
				guarded(e, wsserver.Guard{Signal: signal, Every: time.Hour, Check: func(context.Context) error {
					if calls.Add(1) > 1 {
						tc.fail()
					}
					return nil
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
				wantCause(t, c.conn, wsserver.ErrGuardFailed)
				c.mustRead("in flight")
				c.wantNextClose(1011, "check failed")

				logs := e.logs.String()
				if strings.Contains(logs, secretValue) {
					t.Errorf("the panic value is logged: %s", logs)
				}
				panicked := strings.Contains(logs, `"level":"ERROR","msg":"websocket session check panicked"`)
				if panicked != (tc.panicType != "") {
					t.Errorf("panic logged = %v: %s", panicked, logs)
				}
				if panicked && (!strings.Contains(logs, `"panic_type":"`+tc.panicType+`"`) ||
					!strings.Contains(logs, `"stack":"goroutine `) || !strings.Contains(logs, `"user_id":"alice"`)) {
					t.Errorf("log = %s", logs)
				}
			})
		})
	}
}

// A close status function that panics or never returns means the default.
func TestCloseStatusPanic(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(){
		"panic":  func() { panic(secretValue) },
		"Goexit": runtime.Goexit,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testCloseStatusFails(t, fail, name == "panic")
		})
	}
}

func testCloseStatusFails(t *testing.T, fail func(), panics bool) {
	t.Helper()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		e.opts = []wsserver.ConnOption{wsserver.WithCloseStatus(func(error) (wsserver.StatusCode, string, bool) {
			fail()
			return 4000, "unreachable", true
		})}
		signal := make(chan struct{}, 1)
		var revoked atomic.Bool
		guarded(e, wsserver.Guard{Signal: signal, Check: func(context.Context) error {
			if revoked.Load() {
				return wsserver.ErrSessionEnded
			}
			return nil
		}})
		c := e.connect()
		defer c.drop()
		revoked.Store(true)
		signal <- struct{}{}
		c.wantClose(1008, "session ended")
		wantCause(t, c.conn, wsserver.ErrSessionEnded)
		logs := e.logs.String()
		if strings.Contains(logs, `"msg":"websocket close status panicked"`) != panics ||
			panics && !strings.Contains(logs, `"panic_type":"string"`) || strings.Contains(logs, secretValue) {
			t.Errorf("log = %s", logs)
		}
	})
}
