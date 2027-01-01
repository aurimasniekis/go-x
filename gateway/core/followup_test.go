//nolint:bodyclose // CONNECT replies have no body, and the connection is closed
package gateway_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// uploaded is what one upstream connection received, and how it ended.
type uploaded struct {
	data string
	err  error // nil for a clean end
}

// uploadSink is an upstream that takes one upload. arrived is closed at its first
// byte.
func uploadSink(t *testing.T) (target string, arrived <-chan struct{}, got <-chan uploaded) {
	t.Helper()
	l := listen(t)
	first, result, done := make(chan struct{}), make(chan uploaded, 1), make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		var all []byte
		buf := make([]byte, 64)
		for {
			n, err := c.Read(buf)
			if n > 0 && len(all) == 0 {
				close(first)
			}
			all = append(all, buf[:n]...)
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				result <- uploaded{string(all), err}
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
	})
	return net.JoinHostPort(gatewaytest.Host, portText(portOf(t, l.Addr().String()))), first, result
}

// openUpload opens an opaque connection to target through the entry.
func openUpload(t *testing.T, entry, target string) (*env, *net.TCPConn) {
	t.Helper()
	mode := gateway.WithTLSMode(gateway.TLSSelective)
	var (
		e    *env
		conn net.Conn
	)
	if entry == "forwarded" {
		e = transparentEnv(t, mode)
		e.decider.Set(allowTunnels)
		conn = serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: target}}).dial(t)
	} else {
		e = newEnv(t, mode)
		e.decider.Set(allowTunnels)
		var reply *http.Response
		conn, reply = e.connect("alice", target)
		if reply.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT: %d", reply.StatusCode)
		}
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatal("not a TCP connection")
	}
	return e, tcp
}

// The upstream of a tunnel can tell a cut or a failed upload from a finished
// one.
func TestTheUpstreamCanTellACutFromAnEnd(t *testing.T) {
	t.Parallel()
	endings := map[string]func(*env, *net.TCPConn){
		"disconnected": func(e *env, _ *net.TCPConn) { e.gateway.Disconnect("alice") },
		"client reset": func(_ *env, c *net.TCPConn) {
			_ = c.SetLinger(0)
			_ = c.Close()
		},
		"finished": func(_ *env, c *net.TCPConn) { _ = c.CloseWrite() },
	}
	for _, entry := range []string{"proxy", "forwarded"} {
		for name, ending := range endings {
			t.Run(entry+"/"+name, func(t *testing.T) {
				t.Parallel()
				target, arrived, got := uploadSink(t)
				e, conn := openUpload(t, entry, target)
				if _, err := io.WriteString(conn, "upload"); err != nil {
					t.Fatal(err)
				}
				select {
				case <-arrived:
				case <-time.After(10 * time.Second):
					t.Fatal("nothing arrived")
				}
				ending(e, conn)
				u := <-got
				switch {
				case name == "finished":
					if u.err != nil || u.data != "upload" {
						t.Errorf("the finished upload ended with %q, %v", u.data, u.err)
					}
				case !errors.Is(u.err, syscall.ECONNRESET):
					t.Errorf("the upstream got %v, want a reset", u.err)
				}
			})
		}
	}
}

// Bytes sent with the CONNECT do not make a cut look like an end.
func TestACutTunnelWithBufferedBytesIsBrokenOff(t *testing.T) {
	t.Parallel()
	e, up := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective)), greeter(t)
	e.decider.Set(allowTunnels)
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT "+up.target()+" HTTP/1.1\r\nHost: "+up.target()+
		"\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\nearly")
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
}

// closeSpy is a wrapper of a listener that can be seen through, as a TLS
// connection can, and wants its own Close.
type closeSpy struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *closeSpy) NetConn() net.Conn { return c.Conn }

func (c *closeSpy) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type spyListener struct {
	net.Listener
	accepted chan *closeSpy
}

func (l spyListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	spy := &closeSpy{Conn: c, closed: make(chan struct{})}
	l.accepted <- spy
	return spy, nil
}

// A connection cut before it is taken over is closed by its listener alone.
func TestACutWaitingConnectionRunsTheWrappersClose(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	l := spyListener{&portListener{Listener: listen(t), port: 443}, make(chan *closeSpy, 1)}
	spy := cutAt(t, e, l, gateway.Transparent{}, func(net.Conn) {
		eventually(t, "a flow", func() bool { return e.gateway.Stats().Flows == 1 })
	})
	select {
	case <-spy.closed:
	case <-time.After(10 * time.Second):
		t.Error("the wrapper was not closed")
	}
}

// cutAt serves one connection to l, waits for ready and disconnects its client.
func cutAt(t *testing.T, e *env, l spyListener, plan gateway.Transparent, ready func(net.Conn)) *closeSpy {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- e.gateway.ServeTransparent(ctx, l, plan) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; !errors.Is(err, context.Canceled) {
			t.Errorf("ServeTransparent: %v", err)
		}
	})
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	spy := <-l.accepted
	ready(conn)
	e.gateway.Disconnect("alice")
	brokenOff(t, conn)
	return spy
}

type attachFunc func()

func (f attachFunc) Attach(context.Context, string, string, *http.Request) (func(int), error) {
	f()
	return nil, errors.New("unreachable")
}

// wantOneEnd checks that the audit holds the start and exactly one end.
func wantOneEnd(t *testing.T, e *env, events *audit.MemorySink, action, reason string) {
	t.Helper()
	if got := e.next(); got.Code != reason {
		t.Errorf("summary %+v", got)
	}
	eventually(t, "no flow", func() bool { return e.gateway.Stats().Flows == 0 })
	recorded := events.Events()
	if len(recorded) != 2 || recorded[0].Action != "gateway.allow" || recorded[1].Action != action || recorded[1].Reason != reason {
		t.Errorf("audited %+v", recorded)
	}
	if n := len(e.summary); n != 0 {
		t.Errorf("%d more summaries", n)
	}
}

func TestCredentialsThatFailHardLeaveAnEnd(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]attachFunc{
		"panic": func() { panic("no") },
		"exit":  runtime.Goexit,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithCredentials(fail))
			e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{Allow: true, Credential: "c"}, nil
			})
			if code, err := status(t.Context(), e.client("alice"), "http://"+e.server.Addr()+"/x"); err == nil {
				t.Errorf("answered %d", code)
			}
			wantOneEnd(t, e, e.audit, "gateway.end", "internal_error")
		})
	}
}

// onStart runs run while the start of a flow is being recorded.
type onStart struct {
	audit.Sink
	run func()
}

func (s onStart) Write(ctx context.Context, e audit.Event) error {
	if e.Action == "gateway.allow" {
		s.run()
	}
	return s.Sink.Write(ctx, e)
}

func TestShutdownWhileAStartIsRecordedLeavesAnEnd(t *testing.T) {
	t.Parallel()
	var (
		e      *env
		s      *transparent
		down   = make(chan error, 1)
		events = &audit.MemorySink{}
	)
	e = transparentEnv(t, gateway.WithAudit(audit.New(onStart{events, func() {
		go func() { down <- e.gateway.Shutdown(context.Background()) }()
		// Shutdown closes the listeners once it refuses what is new.
		s.served <- <-s.served
	}})))
	s = serve(t, e.gateway, 443, gateway.Transparent{})
	if _, err := s.tlsTo(t, e.caConfig(gatewaytest.Host)); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Errorf("handshake: %v", err)
	}
	if err := <-down; err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	wantOneEnd(t, e, events, "gateway.cancel", "shutting_down")
}

// A panic in the observer, which runs after the record, adds no second one.
func TestAFailingObserverAddsNoRecord(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		decide  func(context.Context, gateway.Operation, bool) (gateway.Verdict, error)
		actions string
	}{
		"refused": {func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{}, nil
		}, "gateway.deny"},
		"ended": {allowTunnels, "gateway.allow gateway.end"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target, _, _ := uploadSink(t)
			e := transparentEnv(t, gateway.WithTLSMode(gateway.TLSSelective),
				gateway.WithObserver(func(gateway.Summary) { panic("no") }))
			e.decider.Set(tt.decide)
			s := serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: target}})
			c := s.dial(t)
			if tcp, ok := c.(*net.TCPConn); ok {
				_ = tcp.CloseWrite()
			}
			_, _ = io.Copy(io.Discard, c)
			// Shutdown returns once the connection has been dealt with.
			if err := e.gateway.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			var actions []string
			for _, event := range e.audit.Events() {
				actions = append(actions, event.Action)
			}
			if got := strings.Join(actions, " "); got != tt.actions {
				t.Errorf("audited %q, want %q", got, tt.actions)
			}
		})
	}
}

// unfinished sends a request to the host that announces more body than it
// sends.
func unfinished(t *testing.T, e *env, host string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, err = io.WriteString(conn, "POST http://"+host+"/x HTTP/1.1\r\nHost: "+host+
		"\r\nContent-Length: 100\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\npart")
	if err != nil {
		t.Fatal(err)
	}
	return conn, bufio.NewReader(conn)
}

// answeredAndClosed reads the answer and the end of the connection, within the
// time.
func answeredAndClosed(t *testing.T, conn net.Conn, r *bufio.Reader, want int, within time.Duration) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(within))
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != want {
		t.Fatalf("got %d, %v", resp.StatusCode, err)
	}
	var timeout net.Error
	if _, err := r.ReadByte(); err == nil || errors.As(err, &timeout) && timeout.Timeout() {
		t.Errorf("the connection stayed: %v", err)
	}
}

// A request that is answered before its body is finished, by the upstream or
// because there is none, does not leave the client's connection waiting for the
// rest.
func TestAnEarlyAnswerDoesNotWaitForTheBody(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		answer, framing string
		want            int
	}{
		"answered":       {"HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\n\r\n", "Content-Length: 100\r\n\r\npart", http.StatusAccepted},
		"chunked upload": {"HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\n\r\n", "Transfer-Encoding: chunked\r\n\r\n4\r\npart\r\n", http.StatusAccepted},
		"no upstream":    {"", "Content-Length: 100\r\n\r\npart", http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithReadHeaderTimeout(200*time.Millisecond))
			early := listen(t)
			done := make(chan struct{})
			go func() {
				defer close(done)
				c, err := early.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				_ = c.SetDeadline(time.Now().Add(20 * time.Second))
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				_, _ = io.WriteString(c, tt.answer)
				_, _ = io.Copy(io.Discard, c)
			}()
			t.Cleanup(func() {
				_ = early.Close()
				<-done
			})
			if tt.answer == "" {
				_ = early.Close() // nothing listens there
			}
			host := net.JoinHostPort(gatewaytest.Host, portText(portOf(t, early.Addr().String())))
			conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_, _ = io.WriteString(conn, "POST http://"+host+"/x HTTP/1.1\r\nHost: "+host+
				"\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n"+tt.framing)
			answeredAndClosed(t, conn, bufio.NewReader(conn), tt.want, 4*time.Second)
		})
	}
}

// A body that was sent whole leaves the connection to be used again.
func TestAFinishedBodyKeepsTheConnection(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	host := e.server.Addr()
	r := bufio.NewReader(conn)
	for _, framing := range []string{"Content-Length: 4\r\n\r\npart", "Transfer-Encoding: chunked\r\n\r\n4\r\npart\r\n0\r\n\r\n"} {
		_, _ = io.WriteString(conn, "POST http://"+host+"/x HTTP/1.1\r\nHost: "+host+
			"\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n"+framing)
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Close {
			t.Fatalf("got %d, closing %v", resp.StatusCode, resp.Close)
		}
	}
}

// A refused client has the shorter of 5 seconds and the read header timeout to
// finish its body.
func TestTheWaitForARefusedBody(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ header, within time.Duration }{
		"the read header timeout": {200 * time.Millisecond, 4 * time.Second},
		"five seconds":            {time.Hour, 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithReadHeaderTimeout(tt.header))
			e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return gateway.Verdict{}, nil })
			conn, r := unfinished(t, e, e.server.Addr())
			answeredAndClosed(t, conn, r, http.StatusForbidden, tt.within)
		})
	}
}

// deadlines records the read deadlines set on a response.
type deadlines struct {
	*httptest.ResponseRecorder
	mu   sync.Mutex
	read []time.Time
}

func (d *deadlines) SetReadDeadline(at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read = append(d.read, at)
	return nil
}

func (d *deadlines) SetWriteDeadline(time.Time) error { return nil }

// later reports whether the reading was given time after start.
func (d *deadlines) later(start time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.ContainsFunc(d.read, func(at time.Time) bool { return at.After(start) })
}

// What already ended the reading of a body is not given more time by the
// refusal.
func TestARefusalKeepsAnEndedRead(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		body   io.Reader
		decide func(*env, context.Context, gateway.Operation) error
		want   bool // the client is given time to finish
	}{
		"refused": {strings.NewReader("part"), func(*env, context.Context, gateway.Operation) error { return nil }, true},
		"cut": {strings.NewReader("part"), func(e *env, _ context.Context, _ gateway.Operation) error {
			e.gateway.Disconnect("alice")
			return nil
		}, false},
		"broken body": {iotest.ErrReader(io.ErrUnexpectedEOF), func(_ *env, ctx context.Context, op gateway.Operation) error {
			_, err := op.BodyDigest(ctx, 1000)
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.decider.Set(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				return gateway.Verdict{}, tt.decide(e, ctx, op)
			})
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+e.server.Addr()+"/x", tt.body)
			r.ContentLength = 100
			r.Header.Set("Proxy-Authorization", "Basic YWxpY2U6YWxpY2U=")
			w := &deadlines{ResponseRecorder: httptest.NewRecorder()}
			start := time.Now()
			e.gateway.ServeHTTP(w, r)
			if w.Code < 400 || w.later(start) != tt.want {
				t.Errorf("got %d, deadlines %v after %v", w.Code, w.read, start)
			}
		})
	}
}
