package wsserver_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/wsserver"
)

// A Group's drain ends the connections, after the queue is sent, and
// Shutdown waits for them.
func TestGroupDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		group := &httpserver.Group{}
		group.AddListener("web", e.http, e.ln)
		ctx, stop := context.WithCancel(t.Context())
		ran := make(chan error, 1)
		go func() { ran <- group.Run(ctx) }()

		c := e.connect()
		defer c.drop()
		if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("last")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		stop()
		c.mustRead("last")
		c.wantClose(1001, "")
		wantCause(t, c.conn, wsserver.ErrDraining)
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if err := e.ws.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

// A request that arrives while the group drains is refused.
func TestAcceptWhileDraining(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		inHandler, proceed := make(chan struct{}), make(chan struct{})
		next := e.http.Handler
		e.http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(inHandler)
			<-proceed
			next.ServeHTTP(w, r)
		})
		group := &httpserver.Group{}
		group.AddListener("web", e.http, e.ln)
		ctx, stop := context.WithCancel(t.Context())
		ran := make(chan error, 1)
		go func() { ran <- group.Run(ctx) }()

		response := make(chan int, 1)
		go func() {
			r := upgradeRequest(t, e.ticket(subject()))
			r.RequestURI, r.URL.Scheme, r.URL.Host = "", "http", "app.example.com"
			resp, err := e.ln.client().Do(r)
			if err != nil {
				t.Error(err)
				response <- 0
				return
			}
			_ = resp.Body.Close()
			response <- resp.StatusCode
		}()
		<-inHandler
		stop()
		synctest.Wait()
		close(proceed)
		if got := <-response; got != http.StatusServiceUnavailable {
			t.Errorf("status = %d", got)
		}
		if err := <-e.refused; !errors.Is(err, wsserver.ErrDraining) {
			t.Errorf("error = %v", err)
		}
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

func TestShutdown(t *testing.T) {
	t.Parallel()

	t.Run("waits and refuses", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			c := e.connect()
			defer c.drop()
			done := make(chan error, 2)
			for range 2 {
				go func() { done <- e.ws.Shutdown(t.Context()) }()
			}
			c.wantClose(1001, "")
			for range 2 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if err := e.ws.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			tickets := e.ticket(subject())
			rec, err := accept(t, e.ws, refusalCase{}, upgradeRequest(t, tickets))
			wantRefusal(t, rec, err, refusalCase{status: 503, code: "unavailable", err: wsserver.ErrDraining})
		})
	})

	t.Run("cuts at its deadline", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			e.opts = []wsserver.ConnOption{wsserver.WithCloseTimeout(time.Hour), wsserver.WithWriteTimeout(time.Hour)}
			c := e.connect()
			defer c.drop()
			if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("never read")); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			start := time.Now()
			if err := e.ws.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Shutdown = %v", err)
			}
			if d := time.Since(start); d != 2*time.Second {
				t.Errorf("returned after %v of fake time", d)
			}
			c.wantClose(-1, "")
		})
	})

	t.Run("a check that ignores its context", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			check := switchCheck{gate: make(chan struct{})}
			signal := make(chan struct{}, 1)
			guarded(e, wsserver.Guard{Check: check.check, Signal: signal})
			c := e.connect()
			defer c.drop()
			go c.closeStatus()
			signal <- struct{}{}
			synctest.Wait()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if err := e.ws.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Shutdown = %v", err)
			}
			close(check.gate)
		})
	})

	t.Run("parallel accepts", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			release := make(chan struct{})
			guarded(e, wsserver.Guard{Check: func(context.Context) error { <-release; return nil }})
			dialed := make(chan *client, 1)
			go func() { dialed <- e.connect() }()
			synctest.Wait()
			done := make(chan error, 1)
			go func() { done <- e.ws.Shutdown(t.Context()) }()
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("Shutdown did not wait for the accept: %v", err)
			default:
			}
			close(release)
			c := <-dialed
			defer c.drop()
			c.wantClose(1001, "")
			wantCause(t, c.conn, wsserver.ErrDraining)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	})
}

// Nothing secret reaches the log: no ticket, cookie, session ID, message,
// close reason or path.
func TestLogging(t *testing.T) {
	t.Parallel()
	const cookie, sent, received, reason = "cookie-value", "text-from-server", "text-from-client", "peer-reason"
	s := subject()
	s.SessionID = "session-id-value"
	var tickets []string

	run(t, func(t *testing.T, e *env) {
		t.Helper()
		e.upgrade = func(r *http.Request) wsserver.Upgrade {
			return wsserver.Upgrade{Subject: s, Protocols: []string{protocol}, Guard: goodGuard()}
		}
		ticket := func() string {
			tickets = append(tickets, strings.TrimPrefix(e.ticket(s), "ticket."))
			return "ticket." + tickets[len(tickets)-1]
		}
		for _, c := range refusalCases() {
			r := upgradeRequest(t, ticket())
			r.Header.Set("Cookie", "__Host-session="+cookie)
			r.Pattern = "/socket/{id}"
			_, _ = accept(t, e.ws, c, r)
		}
		r := upgradeRequest(t, ticket())
		r.Header.Set("Origin", "https://"+strings.Repeat("a", 300)+".example")
		_, _ = accept(t, e.ws, refusalCase{}, r)

		e.upgrade = func(*http.Request) wsserver.Upgrade {
			return wsserver.Upgrade{Subject: subject(), Protocols: []string{protocol}, Guard: goodGuard()}
		}
		c := e.connect()
		defer c.drop()
		c.write(received)
		if _, _, err := c.conn.Read(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := c.conn.Send(t.Context(), wsserver.Bulk, wsserver.Text, []byte(sent)); err != nil {
			t.Fatal(err)
		}
		c.mustRead(sent)
		_ = c.ws.Close(4000, reason)
		<-c.conn.Done()
		synctest.Wait()

		logs := e.logs.String()
		for _, want := range []string{
			`"msg":"websocket refused"`, `"msg":"websocket closed"`, `"reason":"session check failed"`,
			`"level":"WARN"`, `"level":"INFO"`, `"level":"DEBUG"`, `"pattern":"/socket/{id}"`,
			`"reason":"peer closed"`, `"origin":"https://` + strings.Repeat("a", 192) + `"`,
		} {
			if !strings.Contains(logs, want) {
				t.Errorf("the log lacks %s", want)
			}
		}
		secrets := append([]string{cookie, sent, received, reason, "session-id-value", "ses_1", "/socket/42"}, tickets...)
		for _, secret := range secrets {
			if strings.Contains(logs, secret) {
				t.Errorf("the log has %q", secret)
			}
		}
	})
}

// The end of a connection is logged with a fixed word for its cause.
func TestLoggedEndReasons(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  func(t *testing.T, e *env, c *client)
		want string
	}{
		"close": {func(t *testing.T, _ *env, c *client) {
			t.Helper()
			if err := c.conn.Close(wsserver.StatusNormal, ""); err != nil {
				t.Fatal(err)
			}
		}, "closed"},
		"draining": {func(t *testing.T, e *env, _ *client) {
			t.Helper()
			if err := e.ws.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, "draining"},
		"ping timeout": {func(*testing.T, *env, *client) { time.Sleep(time.Minute) }, "ping timeout"},
		"write timeout": {func(t *testing.T, _ *env, c *client) {
			t.Helper()
			if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, nil); err != nil {
				t.Fatal(err)
			}
			<-c.conn.Done()
		}, "write timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				c := e.connect()
				defer c.drop()
				if name == "close" || name == "draining" {
					go c.closeStatus()
				}
				tc.end(t, e, c)
				<-c.conn.Done()
				time.Sleep(time.Minute)
				if want := `"reason":"` + tc.want + `"`; !strings.Contains(e.logs.String(), want) {
					t.Errorf("log: %s", e.logs.String())
				}
			})
		})
	}
}
