//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// newKinds are the flows that reach the gateway without being a proxy request
// as it was before.
var newKinds = []string{
	"websocket proxy", "websocket proxy inspected", "websocket transparent tls", "websocket transparent http",
	"transparent tunnel", "transparent stream", "transparent http stream", "forward",
	"waiting for a hello", "idle http connection",
}

// live is an open flow: done blocks until the gateway has closed it.
type live func()

// openNew opens a flow of the kind for alice.
func openNew(t *testing.T, kind, action string) (*env, live) {
	t.Helper()
	echo := greeter(t)
	e := transparentEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		// Tunnel what is meant to be one: its client trusts the upstream.
		return gateway.Verdict{Allow: true, Upgrade: true, Passthrough: kind == "transparent tunnel" || kind == "forward"}, nil
	})
	if strings.HasPrefix(kind, "websocket") {
		e.up.respond = switching("websocket")
	}
	untilClosed := func(r io.Reader) live {
		return func() { socket{r: bufio.NewReader(r)}.ends(t) }
	}
	// A connection that waits, for a hello or between requests, is closed
	// without being cut at Shutdown, so a clean close is right for it then.
	untilWaitingClosed := func(r io.Reader) live {
		if action == "shutdown" {
			return func() { closed(t, r) }
		}
		return untilClosed(r)
	}
	switch kind {
	case "websocket proxy", "websocket proxy inspected", "websocket transparent tls", "websocket transparent http":
		s := e.dialSocket(kind[len("websocket "):], "")
		s.line(t, "hello")
		s.line(t, "early")
		return e, func() { s.ends(t) }
	case "transparent tunnel", "transparent stream":
		port := portOf(t, e.server.TLSAddr())
		s := serve(t, e.gateway, port, on(port, gateway.ServiceTLS))
		pool := e.ca.Pool()
		if kind == "transparent tunnel" {
			pool = e.server.Pool()
		}
		body := openStream(t, s.client(t, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}), e.server.URL("/stream"))
		return e, func() { drain(t, body) }
	case "transparent http stream":
		port := portOf(t, e.server.Addr())
		s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
		body := openStream(t, s.client(t, nil), e.server.PlainURL("/stream"))
		return e, func() { drain(t, body) }
	case "forward":
		s := serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: echo.target()}})
		c := s.dial(t)
		r := bufio.NewReader(c)
		if line, err := r.ReadString('\n'); line != "hello\n" {
			t.Fatalf("read %q, %v", line, err)
		}
		return e, untilClosed(r)
	case "waiting for a hello":
		s := serve(t, e.gateway, 443, gateway.Transparent{})
		c := s.dial(t)
		eventually(t, "the connection", func() bool { return e.gateway.Stats().Flows == 1 })
		return e, untilWaitingClosed(c)
	}
	port := portOf(t, e.server.Addr())
	s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
	c := s.dial(t)
	resp, _ := send(t, c, "GET /x HTTP/1.1\r\nHost: "+e.server.Addr()+"\r\n\r\n")
	if resp.StatusCode != http.StatusOK {
		// The upstream of this environment upgrades only what asks for it.
		t.Fatalf("status %d", resp.StatusCode)
	}
	// The answer can arrive before the request's flow has ended.
	eventually(t, "end of the request", func() bool { return e.gateway.Stats().Flows == 1 })
	return e, untilWaitingClosed(c)
}

// drain reads a stream that the gateway cuts: it must not end cleanly.
func drain(t *testing.T, body io.Reader) {
	t.Helper()
	if _, err := io.ReadAll(body); err == nil {
		t.Error("the cut response ended cleanly")
	}
}

// eventually waits for what the gateway does on its own goroutines.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

// Disconnect, Invalidate, Shutdown and CutWhere cut every new kind of flow.
func TestNewFlowsAreCut(t *testing.T) {
	t.Parallel()
	actions := map[string]func(*testing.T, *env){
		"disconnect": func(t *testing.T, e *env) {
			t.Helper()
			if n, open := e.gateway.Disconnect("bob"), e.gateway.Stats().Flows; n != 0 || open == 0 {
				t.Errorf("Disconnect of another cut %d of %d", n, open)
			}
			open := e.gateway.Stats().Flows
			if n := e.gateway.Disconnect("alice"); n != open {
				t.Errorf("Disconnect cut %d of %d", n, open)
			}
		},
		"invalidate": func(_ *testing.T, e *env) {
			e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{}, nil
			})
			e.gateway.Invalidate()
		},
		"shutdown": func(t *testing.T, e *env) {
			t.Helper()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := e.gateway.Shutdown(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Shutdown: %v", err)
			}
		},
		"cut where": func(t *testing.T, e *env) {
			t.Helper()
			decided := len(e.decider.Calls())
			open := e.gateway.Stats().Flows
			if n := e.gateway.CutWhere(func(f gateway.Flow) bool { return f.Identity.ID == "alice" }); n != open {
				t.Errorf("CutWhere cut %d of %d", n, open)
			}
			if len(e.decider.Calls()) != decided {
				t.Error("the Decider was asked")
			}
		},
	}
	for _, kind := range newKinds {
		for name, act := range actions {
			// A connection that has not been decided is not re-decided.
			if name == "invalidate" && (kind == "waiting for a hello" || kind == "idle http connection") {
				continue
			}
			t.Run(kind+"/"+name, func(t *testing.T) {
				t.Parallel()
				e, done := openNew(t, kind, name)
				act(t, e)
				done()
				eventually(t, "end of the flows", func() bool { return e.gateway.Stats().Flows == 0 })
			})
		}
	}
}

func TestCutWhereSelects(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithCredentials(tokenCredentials{}))
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		v := gateway.Verdict{Allow: true, Revision: "r1"}
		if op.Protocol == gateway.ProtocolHTTP && op.Identity.ID == "alice" {
			v.Credential = "api"
		}
		return v, nil
	})
	mine, theirs := e.open("http2 stream", "alice"), e.open("http1 download", "bob")
	t.Cleanup(func() {
		mine.close()
		theirs.close()
	})
	if n := e.gateway.CutWhere(nil); n != 0 {
		t.Errorf("no match cut %d", n)
	}
	var seen []gateway.Flow
	e.gateway.CutWhere(func(f gateway.Flow) bool {
		seen = append(seen, f)
		return false
	})
	// alice's connection and request, bob's request.
	if len(seen) != 3 {
		t.Fatalf("saw %d flows", len(seen))
	}
	for _, f := range seen {
		connection := f.Operation.Protocol == gateway.ProtocolConnect
		wantCredential := ""
		if !connection && f.Identity.ID == "alice" {
			wantCredential = "api"
		}
		if f.Revision != "r1" || f.Credential != wantCredential || f.Operation.Host != gatewaytest.Host || f.Operation.BodyDigest != nil {
			t.Errorf("flow %+v", f)
		}
	}
	if n := e.gateway.CutWhere(func(f gateway.Flow) bool { return f.Credential == "api" }); n != 1 {
		t.Errorf("cut %d", n)
	}
	if err := mine.read(); err == nil {
		t.Error("the flow with the credential ran on")
	}
	if got := e.ended(gateway.ProtocolHTTP); got.Code != "cut" {
		t.Errorf("code %q", got.Code)
	}
	close(e.up.release)
	if err := theirs.read(); err != nil {
		t.Errorf("the other flow: %v", err)
	}
}

func TestStatsPending(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	release := make(chan struct{})
	e.decider.Set(func(ctx context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
		if !first {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return gateway.Verdict{Allow: true}, nil
	})
	f := e.open("http1 download", "alice")
	t.Cleanup(f.close)
	// A connection that has not been decided runs on no decision.
	serve(t, e.gateway, 443, gateway.Transparent{}).dial(t)
	eventually(t, "the connection", func() bool { return e.gateway.Stats().Flows == 2 })
	if s := e.gateway.Stats(); s.Pending != 0 {
		t.Fatalf("pending %d", s.Pending)
	}
	e.gateway.Invalidate()
	if s := e.gateway.Stats(); s.Pending != 1 {
		t.Errorf("pending %d", s.Pending)
	}
	close(release)
	eventually(t, "re-decision", func() bool { return e.gateway.Stats().Pending == 0 })
	if s := e.gateway.Stats(); s.Flows != 2 {
		t.Errorf("flows %d", s.Flows)
	}
}

func TestServeTransparentEnds(t *testing.T) {
	t.Parallel()
	echo := greeter(t)
	listed, err := gateway.HostList(echo.target())
	if err != nil {
		t.Fatal(err)
	}
	// forwarded opens a forwarded connection and reads its greeting.
	forwarded := func(t *testing.T) (*env, *transparent, net.Conn, *bufio.Reader) {
		t.Helper()
		e := transparentEnv(t, gateway.WithTunnelExceptions(listed))
		e.decider.Set(allowTunnels)
		s := serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: echo.target()}})
		c := s.dial(t)
		r := bufio.NewReader(c)
		if line, err := r.ReadString('\n'); line != "hello\n" {
			t.Fatalf("read %q, %v", line, err)
		}
		return e, s, c, r
	}
	alive := func(t *testing.T, c net.Conn, r *bufio.Reader) {
		t.Helper()
		_, _ = io.WriteString(c, "ping\n")
		if line, err := r.ReadString('\n'); line != "ping\n" {
			t.Fatalf("read %q, %v", line, err)
		}
	}
	t.Run("context", func(t *testing.T) {
		t.Parallel()
		e, s, _, r := forwarded(t)
		s.cancel()
		if err := <-s.served; !errors.Is(err, context.Canceled) {
			t.Errorf("returned %v", err)
		}
		// It waited for the connection it cut.
		if n := e.gateway.Stats().Flows; n != 0 {
			t.Errorf("%d flows", n)
		}
		socket{r: r}.ends(t)
		if got := e.next(); got.Code != "shutting_down" {
			t.Errorf("code %q", got.Code)
		}
	})
	t.Run("listener", func(t *testing.T) {
		t.Parallel()
		_, s, c, r := forwarded(t)
		_ = s.l.Close()
		if err := <-s.served; !errors.Is(err, net.ErrClosed) {
			t.Errorf("returned %v", err)
		}
		alive(t, c, r)
		s.cancel()
		socket{r: r}.ends(t)
	})
	t.Run("graceful shutdown", func(t *testing.T) {
		t.Parallel()
		e, s, c, r := forwarded(t)
		waiting := serve(t, e.gateway, 443, gateway.Transparent{}).dial(t)
		eventually(t, "the connection", func() bool { return e.gateway.Stats().Flows == 2 })
		done := make(chan error, 1)
		go func() { done <- e.gateway.Shutdown(context.Background()) }()
		if err := <-s.served; !errors.Is(err, net.ErrClosed) {
			t.Errorf("returned %v", err)
		}
		// Nothing runs on a connection that waits for its hello.
		closed(t, waiting)
		alive(t, c, r)
		_ = c.Close()
		if err := <-done; err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		if err := e.gateway.ServeTransparent(t.Context(), listen(t), gateway.Transparent{}); !errors.Is(err, net.ErrClosed) {
			t.Errorf("after Shutdown: %v", err)
		}
	})
	t.Run("accept errors", func(t *testing.T) {
		t.Parallel()
		e := transparentEnv(t)
		l := &failingListener{Listener: listen(t), errs: []error{syscall.EMFILE, syscall.ECONNABORTED, io.ErrClosedPipe}}
		if err := e.gateway.ServeTransparent(t.Context(), l, gateway.Transparent{}); !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("returned %v", err)
		}
	})
}

type failingListener struct {
	net.Listener
	errs []error
}

func (l *failingListener) Accept() (net.Conn, error) {
	err := l.errs[0]
	l.errs = l.errs[1:]
	return nil, err
}

// The limit of one identity covers connections that only wait.
func TestTransparentConnectionsCountAsFlows(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t, gateway.WithMaxFlows(1))
	s := serve(t, e.gateway, 443, gateway.Transparent{})
	first := s.dial(t)
	eventually(t, "the connection", func() bool { return e.gateway.Stats().Flows == 1 })
	second := s.dial(t)
	if _, err := io.Copy(io.Discard, second); err != nil {
		t.Fatal(err)
	}
	if got := e.next(); got.Code != "too_many_flows" {
		t.Errorf("code %q", got.Code)
	}
	_ = first.Close()
	if got := e.next(); got.Code != "bad_client_hello" {
		t.Errorf("code %q", got.Code)
	}
}
