//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// Allow alone, which is all a Decider written before upgrades were carried can
// say, upgrades nothing.
func TestAllowAloneDoesNotUpgrade(t *testing.T) {
	t.Parallel()
	for _, entry := range socketEntries {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			e := transparentEnv(t)
			e.up.respond = switching("websocket")
			e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{Allow: true}, nil
			})
			s := e.dialSocket(entry, "")
			body, _ := io.ReadAll(s.resp.Body)
			wantRefusal(t, s.resp, string(body), http.StatusNotImplemented, "upgrade_unsupported")
			if e.up.count() != 0 {
				t.Error("the upstream was asked")
			}
		})
	}
}

// A read-only Decider that binds the body and never heard of WebSocket.
func TestAnOlderDeciderKeepsRefusingUpgrades(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithMaxBody(1))
	e.up.respond = switching("websocket")
	e.decider.Set(func(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
		if op.Protocol == gateway.ProtocolConnect {
			return gateway.Verdict{Allow: op.WillInspect}, nil
		}
		var digest [32]byte
		if first && op.BodyDigest != nil {
			var err error
			if digest, err = op.BodyDigest(ctx, 1000); err != nil {
				return gateway.Verdict{}, err
			}
		}
		return gateway.Verdict{Allow: op.Method == http.MethodGet && digest == sha256.Sum256(nil)}, nil
	})
	s := e.dialSocket("proxy inspected", "")
	body, _ := io.ReadAll(s.resp.Body)
	wantRefusal(t, s.resp, string(body), http.StatusNotImplemented, "upgrade_unsupported")
	if e.up.count() != 0 {
		t.Error("the upstream was asked")
	}
}

func TestWebSocketIsCutWhenItsPermissionChanges(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]gateway.Verdict{
		"no Upgrade":   {Allow: true},
		"a body limit": {Allow: true, Upgrade: true, MaxBody: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.up.respond = switching("websocket")
			s := e.dialSocket("proxy", "")
			s.line(t, "hello")
			s.line(t, "early")
			e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return after, nil })
			e.gateway.Invalidate()
			s.ends(t)
			if got := e.ended(gateway.ProtocolWebSocket); got.Code != "revoked" {
				t.Errorf("code %q", got.Code)
			}
		})
	}
}

// brokenOff checks that a cut connection did not end as a finished one does.
func brokenOff(t *testing.T, r io.Reader) {
	t.Helper()
	// A Read, since io.Copy and io.ReadAll hide an EOF.
	buf := make([]byte, 64)
	var err error
	for err == nil {
		_, err = r.Read(buf)
	}
	var timeout net.Error
	if errors.Is(err, io.EOF) || errors.As(err, &timeout) && timeout.Timeout() {
		t.Errorf("the cut connection ended with %v", err)
	}
}

func TestACutConnectionIsBrokenOff(t *testing.T) {
	t.Parallel()
	t.Run("forwarded", func(t *testing.T) {
		t.Parallel()
		e, up := transparentEnv(t, gateway.WithTLSMode(gateway.TLSSelective)), greeter(t)
		e.decider.Set(allowTunnels)
		s := serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: up.target()}})
		r := bufio.NewReader(s.dial(t))
		if line, err := r.ReadString('\n'); line != "hello\n" {
			t.Fatalf("read %q, %v", line, err)
		}
		e.gateway.Disconnect("alice")
		brokenOff(t, r)
	})
	for name, overTLS := range map[string]bool{"proxy tunnel": false, "tunnel of a proxy over TLS": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, up := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective)), greeter(t)
			e.decider.Set(allowTunnels)
			server := httptest.NewUnstartedServer(e.gateway)
			if overTLS {
				server.StartTLS()
			} else {
				server.Start()
			}
			t.Cleanup(server.Close)
			conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			if overTLS {
				conn = tlsClient(t, conn, "example.com")
			}
			_, _ = io.WriteString(conn, "CONNECT "+up.target()+" HTTP/1.1\r\nHost: "+up.target()+
				"\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n")
			r := bufio.NewReader(conn)
			resp, err := http.ReadResponse(r, nil)
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("CONNECT: %v %v", resp, err)
			}
			if line, err := r.ReadString('\n'); line != "hello\n" {
				t.Fatalf("read %q, %v", line, err)
			}
			e.gateway.Disconnect("alice")
			brokenOff(t, r)
		})
	}
}

// hangingAuthenticator answers when its context ends or release is closed.
func hangingAuthenticator(entered chan<- struct{}, release <-chan struct{}) gateway.ConnAuthenticator {
	return gateway.ConnAuthenticatorFunc(func(ctx context.Context, _ net.Conn) (gateway.Identity, error) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		// An identity that comes after the context has ended is not taken.
		return gateway.Identity{ID: "alice"}, nil
	})
}

func TestShutdownEndsAuthentication(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	e := newEnv(t, gateway.WithDecideTimeout(time.Hour), gateway.WithConnAuthenticator(hangingAuthenticator(entered, nil)))
	serve(t, e.gateway, 443, gateway.Transparent{}).dial(t)
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := e.gateway.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	if got := e.next(); got.Code != "shutting_down" || got.Operation.Identity.ID != "" {
		t.Errorf("summary %+v", got)
	}
}

func TestAuthenticationTimesOut(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	e := newEnv(t, gateway.WithDecideTimeout(50*time.Millisecond), gateway.WithConnAuthenticator(hangingAuthenticator(entered, nil)))
	serve(t, e.gateway, 443, gateway.Transparent{}).dial(t)
	if got := e.next(); got.Code != "unauthenticated" || got.Operation.Identity.ID != "" {
		t.Errorf("summary %+v", got)
	}
}

func TestMaxAuthenticating(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 10), make(chan struct{})
	e := newEnv(t, gateway.WithMaxAuthenticating(2), gateway.WithConnAuthenticator(hangingAuthenticator(entered, release)))
	s := serve(t, e.gateway, 443, gateway.Transparent{})
	s.dial(t)
	s.dial(t)
	<-entered
	<-entered
	if _, err := io.ReadAll(s.dial(t)); err != nil {
		t.Errorf("the connection over the limit: %v", err)
	}
	if got := e.next(); got.Code != "too_many_flows" || len(entered) != 0 {
		t.Errorf("summary %+v", got)
	}
	// The places come free again.
	close(release)
	eventually(t, "the two", func() bool { return e.gateway.Stats().Flows == 2 })
	s.dial(t)
	eventually(t, "the next", func() bool { return e.gateway.Stats().Flows == 3 })
	if len(e.audit.Events()) != 0 {
		t.Error("audited")
	}
	if _, err := gateway.New(gateway.WithMaxAuthenticating(0)); !errors.Is(err, gateway.ErrInvalidOption) {
		t.Errorf("zero: %v", err)
	}
}

type goexitCertificates struct{}

func (goexitCertificates) Certificate(context.Context, string, string) (*tls.Certificate, error) {
	runtime.Goexit()
	return nil, errors.New("unreachable")
}

// A connection whose handling ends by a panic or a Goexit leaves a record.
func TestAFailedConnectionIsRecorded(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		opt    gateway.Option
		action string // "" for a client that was not known
	}{
		"authenticator exits": {gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
			func(context.Context, net.Conn) (gateway.Identity, error) {
				runtime.Goexit()
				return gateway.Identity{}, nil
			})), ""},
		"certificates exit":  {gateway.WithCertificates(goexitCertificates{}), "gateway.deny"},
		"certificates panic": {gateway.WithCertificates(panickingCertificates{}), "gateway.deny"},
		"exceptions exit": {gateway.WithTunnelExceptions(func(gateway.Operation) bool {
			runtime.Goexit()
			return false
		}), "gateway.deny"},
		"exceptions panic": {gateway.WithTunnelExceptions(func(gateway.Operation) bool { panic("no") }), "gateway.deny"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := transparentEnv(t, tt.opt)
			s := serve(t, e.gateway, 443, gateway.Transparent{})
			if _, err := s.tlsTo(t, e.caConfig(gatewaytest.Host)); err == nil {
				t.Fatal("served")
			}
			if got := e.next(); got.Code != "internal_error" {
				t.Errorf("summary %+v", got)
			}
			var actions []string
			for _, event := range e.audit.Events() {
				actions = append(actions, event.Action)
			}
			if strings.Join(actions, " ") != tt.action {
				t.Errorf("audited %q", actions)
			}
			eventually(t, "no flow", func() bool { return e.gateway.Stats().Flows == 0 })
		})
	}
}

// exitingListener gives connections whose SetDeadline, which the gateway calls
// to start a tunnel, exits the goroutine once the start is recorded.
type exitingListener struct {
	net.Listener
	started <-chan struct{}
}

func (l exitingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return exitingConn{c, l.started}, nil
}

type exitingConn struct {
	net.Conn
	started <-chan struct{}
}

func (c exitingConn) NetConn() net.Conn { return c.Conn }

func (c exitingConn) SetDeadline(at time.Time) error {
	if at.IsZero() {
		<-c.started
		runtime.Goexit()
	}
	return c.Conn.SetDeadline(at)
}

// The same after the operation was recorded as allowed: its end is recorded.
func TestAFailureAfterTheStartIsRecorded(t *testing.T) {
	t.Parallel()
	// The reset must not overtake the client's own connect.
	connected := make(chan struct{})
	e := transparentEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
	up := greeter(t)
	e.decider.Set(allowTunnels)
	l := exitingListener{&portListener{Listener: listen(t), port: 5432}, connected}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = e.gateway.ServeTransparent(ctx, l, gateway.Transparent{Forwards: map[uint16]string{5432: up.target()}})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	close(connected)
	brokenOff(t, c)
	if got := e.next(); got.Code != "internal_error" {
		t.Errorf("summary %+v", got)
	}
	events := e.audit.Events()
	if len(events) != 2 || events[0].Action != "gateway.allow" || events[1].Action != "gateway.end" ||
		events[1].Outcome != audit.OutcomeFailure {
		t.Errorf("audited %+v", events)
	}
}

// A Goexit in the tunnel exceptions during a re-decision cuts the tunnel.
func TestExceptionsThatExitCutTheTunnel(t *testing.T) {
	t.Parallel()
	var exit atomic.Bool
	up := greeter(t)
	e := transparentEnv(t, gateway.WithTunnelExceptions(func(gateway.Operation) bool {
		if exit.Load() {
			runtime.Goexit()
		}
		return true
	}))
	e.decider.Set(allowTunnels)
	c, reply := e.connect("alice", up.target())
	if reply.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %d", reply.StatusCode)
	}
	exit.Store(true)
	e.gateway.Invalidate()
	brokenOff(t, c)
	if got := e.ended(gateway.ProtocolConnect); got.Code != "revoked" {
		t.Errorf("code %q", got.Code)
	}
}

// An address in the server name is refused like any other address.
func TestAnAddressAsServerNameIsRefused(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]gateway.Option{
		"default":       nil,
		"with literals": {gateway.WithIPLiterals()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			up := newCounter(t)
			e := transparentEnv(t, append(opts, gateway.WithTLSMode(gateway.TLSSelective))...)
			e.decider.Set(passthrough)
			s := serve(t, e.gateway, up.port(t), on(up.port(t), gateway.ServiceTLS))
			// No client sends it, so it is put into the place of a name.
			hello := strings.Replace(string(helloFor(t, "abcde.com")), "abcde.com", "127.0.0.1", 1)
			c := s.dial(t)
			_, _ = io.WriteString(c, hello)
			_, _ = io.ReadAll(c)
			if got := e.next(); got.Code != "ip_literal" {
				t.Errorf("summary %+v", got)
			}
			if n := up.connections(t); n != 0 || len(e.decider.Calls()) != 0 {
				t.Errorf("%d upstream connections, %d decisions", n, len(e.decider.Calls()))
			}
		})
	}
}

// The time limit of the hello does not outlive it. Network deadlines use the
// wall clock, so this has to wait.
func TestTheHelloDeadlineDoesNotEndATunnel(t *testing.T) {
	t.Parallel()
	// The hello has to arrive within it, on a slow machine too.
	const limit = time.Second
	up := newCounter(t)
	e := transparentEnv(t, gateway.WithTLSMode(gateway.TLSSelective), gateway.WithReadHeaderTimeout(limit))
	e.decider.Set(passthrough)
	s := serve(t, e.gateway, up.port(t), on(up.port(t), gateway.ServiceTLS))
	c := s.dial(t)
	hello := helloFor(t, gatewaytest.Host)
	_, _ = c.Write(hello)
	if _, err := io.ReadFull(c, make([]byte, len(hello))); err != nil {
		t.Fatalf("echo of the hello: %v", err)
	}
	time.Sleep(2 * limit)
	_, _ = io.WriteString(c, "later")
	got := make([]byte, 5)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "later" {
		t.Fatalf("after the limit: %q, %v", got, err)
	}
}

func TestARefusedTLSClientGetsAnAlert(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return gateway.Verdict{}, nil })
	s := serve(t, e.gateway, 443, gateway.Transparent{})
	_, err := s.tlsTo(t, e.caConfig(gatewaytest.Host))
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Errorf("handshake: %v", err)
	}
}

func TestAnInspectedConnectionNeedsItsRequiredRecord(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t, gateway.WithAudit(audit.New(failingSink{})))
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: true, AuditRequired: true}, nil
	})
	if _, reply := e.connect("alice", e.server.TLSAddr()); reply.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("CONNECT: %d", reply.StatusCode)
	}
	s := serve(t, e.gateway, 443, gateway.Transparent{})
	if _, err := s.tlsTo(t, e.caConfig(gatewaytest.Host)); err == nil {
		t.Error("served")
	}
}

// shortDeadline is a writer whose connection keeps a deadline when it is taken
// over, which that of an http.Server does not.
type shortDeadline struct{ http.ResponseWriter }

func (w shortDeadline) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w shortDeadline) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		err = c.SetDeadline(time.Now().Add(300 * time.Millisecond))
	}
	return c, rw, err
}

// The server's deadlines do not end an upgraded connection.
func TestAnUpgradedConnectionHasNoDeadline(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = switching("websocket")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.gateway.ServeHTTP(shortDeadline{w}, r)
	}))
	t.Cleanup(server.Close)
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	host := e.server.Addr()
	_, _ = io.WriteString(conn, "GET http://"+host+"/ws HTTP/1.1\r\nHost: "+host+
		"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n")
	s := socket{conn: conn, r: bufio.NewReader(conn)}
	if s.resp, err = http.ReadResponse(s.r, nil); err != nil || s.resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", s.resp, err)
	}
	s.line(t, "hello")
	time.Sleep(600 * time.Millisecond) // network deadlines use the wall clock
	_, _ = io.WriteString(conn, "later\n")
	s.line(t, "later")
}

func TestCutWhereSeesTheLatestRevision(t *testing.T) {
	t.Parallel()
	var revision atomic.Value
	revision.Store("r1")
	e := newEnv(t)
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		r, _ := revision.Load().(string)
		return gateway.Verdict{Allow: true, Revision: r}, nil
	})
	f := e.open("http1 download", "alice")
	t.Cleanup(f.close)
	revision.Store("r2")
	e.gateway.Invalidate()
	eventually(t, "the re-decision", func() bool { return e.gateway.Stats().Pending == 0 })
	var seen []string
	e.gateway.CutWhere(func(f gateway.Flow) bool {
		seen = append(seen, f.Revision)
		return false
	})
	if strings.Join(seen, " ") != "r2" {
		t.Errorf("revisions %q", seen)
	}
}

// A client that never finishes the body of a refused request is still
// answered, and does not keep its connection.
func TestARefusalDoesNotWaitForTheBody(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithReadHeaderTimeout(200*time.Millisecond))
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return gateway.Verdict{}, nil })
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	host := e.server.Addr()
	resp, body := send(t, conn, "POST http://"+host+"/x HTTP/1.1\r\nHost: "+host+
		"\r\nContent-Length: 100\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\npart")
	wantRefusal(t, resp, body, http.StatusForbidden, "denied")
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("the connection stayed: %v", err)
	}
}

// watchedContext counts what is registered with context.AfterFunc and taken
// back.
type watchedContext struct {
	context.Context //nolint:containedctx // it is a context
	// A Done channel of its own makes the context package use AfterFunc.
	done    chan struct{}
	stopped chan struct{}
}

func (c watchedContext) Done() <-chan struct{} { return c.done }

func (c watchedContext) AfterFunc(f func()) func() bool {
	return func() bool {
		c.stopped <- struct{}{}
		return f != nil
	}
}

// A listener that is gone leaves nothing behind in a context that lives on.
func TestServeTransparentLeavesNothingInItsContext(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	ctx := watchedContext{Context: context.Background(), done: make(chan struct{}), stopped: make(chan struct{}, 1)}
	l := listen(t)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.gateway.ServeTransparent(ctx, l, gateway.Transparent{}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("ServeTransparent: %v", err)
	}
	select {
	case <-ctx.stopped:
	case <-time.After(10 * time.Second):
		t.Error("still registered")
	}
}
