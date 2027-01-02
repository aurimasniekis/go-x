package gateway_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// TestMain fails the run when a goroutine of the module is left behind.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		if left := leftGoroutines(); left != "" {
			// The names come last, where the end of a log shows them.
			fmt.Fprintf(os.Stderr, "%s\n\ngoroutines left behind in:\n%s\n", left, goroutineNames(left))
			code = 1
		}
	}
	os.Exit(code)
}

// goroutineNames are the functions of the module that each stack is in.
func goroutineNames(stacks string) string {
	var names []string
	for g := range strings.SplitSeq(stacks, "\n\n") {
		for line := range strings.SplitSeq(g, "\n") {
			// A stack starts with the innermost call.
			if strings.HasPrefix(line, "github.com/aurimasniekis/go-x/gateway/core") {
				names = append(names, line[:max(strings.LastIndexByte(line, '('), 0)])
				break
			}
		}
	}
	return strings.Join(names, "\n")
}

func leftGoroutines() string {
	http.DefaultClient.CloseIdleConnections()
	var left []string
	for deadline := time.Now().Add(10 * time.Second); ; {
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		left = left[:0]
		for g := range strings.SplitSeq(string(buf), "\n\n") {
			if strings.Contains(g, "go-x/gateway/core") && !strings.Contains(g, "leftGoroutines") {
				left = append(left, g)
			}
		}
		if len(left) == 0 {
			return ""
		}
		if time.Now().After(deadline) {
			return strings.Join(left, "\n\n")
		}
		time.Sleep(10 * time.Millisecond) // exiting goroutines have no event to wait for
	}
}

// upstream records what reaches it. "/stream" sends one line and then waits.
type upstream struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
	release  chan struct{}
	respond  http.HandlerFunc
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	u.mu.Lock()
	u.requests = append(u.requests, r.Clone(context.WithoutCancel(r.Context())))
	u.bodies = append(u.bodies, string(body))
	respond := u.respond
	u.mu.Unlock()
	switch {
	case err != nil:
		return
	case r.URL.Path == "/stream":
		_, _ = io.WriteString(w, "first\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-u.release:
			_, _ = io.WriteString(w, "last\n")
		case <-r.Context().Done():
		}
	case respond != nil:
		respond(w, r)
	default:
		_, _ = io.WriteString(w, "ok")
	}
}

func (u *upstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func (u *upstream) last(t *testing.T) (*http.Request, string) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.requests) == 0 {
		t.Fatal("nothing reached the upstream")
	}
	return u.requests[len(u.requests)-1], u.bodies[len(u.bodies)-1]
}

// testClock is a fake clock that tells which timers were asked for.
type testClock struct {
	*clock.Fake
	asked chan time.Duration
}

func newTestClock() *testClock {
	return &testClock{Fake: clock.NewFake(time.Now()), asked: make(chan time.Duration, 1000)}
}

func (c *testClock) After(d time.Duration) <-chan time.Time {
	ch := c.Fake.After(d)
	c.asked <- d
	return ch
}

// await returns once a timer of d is pending.
func (c *testClock) await(t *testing.T, d time.Duration) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case got := <-c.asked:
			if got == d {
				return
			}
		case <-timeout:
			t.Fatalf("no timer of %s", d)
		}
	}
}

type env struct {
	t        *testing.T
	up       *upstream
	server   *gatewaytest.Upstream
	decider  *gatewaytest.Decider
	ca       *gatewaytest.CA
	gateway  *gateway.Gateway
	proxy    *gatewaytest.Server
	summary  chan gateway.Summary
	audit    *audit.MemorySink
	identity gatewaytest.Authenticator
}

// newEnv builds a gateway in front of an upstream. The decider allows
// everything, and opts override the defaults.
func newEnv(t *testing.T, opts ...gateway.Option) *env {
	t.Helper()
	e := &env{
		t:       t,
		up:      &upstream{release: make(chan struct{})},
		decider: gatewaytest.Allow(gateway.Verdict{Upgrade: true}),
		ca:      gatewaytest.NewCA(t),
		summary: make(chan gateway.Summary, 100),
		audit:   &audit.MemorySink{},
		identity: gatewaytest.Authenticator{
			"alice": {ID: "alice", Tenant: "blue"},
			"bob":   {ID: "bob"},
		},
	}
	e.server = gatewaytest.NewUpstream(t, e.up)
	all := append(e.server.Options(),
		gateway.WithAuthenticator(e.identity),
		gateway.WithDecider(e.decider),
		gateway.WithCertificates(e.ca),
		gateway.WithAudit(audit.New(e.audit)),
		gateway.WithObserver(func(s gateway.Summary) { e.summary <- s }),
	)
	g, err := gateway.New(append(all, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e.gateway = g
	e.proxy = gatewaytest.NewServer(t, g)
	return e
}

// client trusts the gateway's CA: for plain HTTP and inspected connections.
func (e *env) client(user string) *http.Client { return e.proxy.Client(e.t, user, e.ca.Pool()) }

// tunnelClient trusts the upstream: it only works through a tunnel.
func (e *env) tunnelClient(user string) *http.Client {
	return e.proxy.Client(e.t, user, e.server.Pool())
}

// ended waits for the next summary with the protocol.
func (e *env) ended(protocol string) gateway.Summary {
	e.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case s := <-e.summary:
			if s.Operation.Protocol == protocol {
				return s
			}
		case <-timeout:
			e.t.Fatalf("no %s flow ended", protocol)
		}
	}
}

func get(t *testing.T, c *http.Client, url string) (*http.Response, string) {
	t.Helper()
	return do(t, c, http.MethodGet, url, nil, nil)
}

func do(t *testing.T, c *http.Client, method, url string, body io.Reader, header http.Header) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(req.Header, header)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read: %v", method, url, err)
	}
	return resp, string(b)
}

// status sends a GET and returns the status, or 0 for none. It is safe on any
// goroutine.
func status(ctx context.Context, c *http.Client, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	return resp.StatusCode, resp.Body.Close()
}

// refusalCode returns the code of a refusal body.
func refusalCode(body string) string {
	var r struct{ Code string }
	_ = json.Unmarshal([]byte(body), &r)
	return r.Code
}

func wantRefusal(t *testing.T, resp *http.Response, body string, status int, code string) {
	t.Helper()
	if resp.StatusCode != status || refusalCode(body) != code {
		t.Errorf("got %d %q, want %d %q", resp.StatusCode, body, status, code)
	}
}

// connect sends a CONNECT by hand and returns the connection and the reply.
func (e *env) connect(user, target string) (net.Conn, *http.Response) {
	e.t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(e.t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	req := &http.Request{Header: http.Header{}}
	req.SetBasicAuth(user, user)
	_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n",
		target, target, req.Header.Get("Authorization"))
	if err != nil {
		e.t.Fatal(err)
	}
	return conn, readResponse(e.t, conn)
}

// send writes raw bytes of a request and reads the response.
func send(t *testing.T, conn net.Conn, raw string) (*http.Response, string) {
	t.Helper()
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	resp := readResponse(t, conn)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// raw sends a request to the proxy byte for byte.
func (e *env) raw(request string) (*http.Response, string) {
	e.t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(e.t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	return send(e.t, conn, request)
}

// tlsClient starts TLS inside an accepted CONNECT.
func tlsClient(t *testing.T, conn net.Conn, serverName string) *tls.Conn {
	t.Helper()
	// The test reads what the gateway answers to a wrong name, which a
	// client that verifies would never send a request to see.
	c := tls.Client(conn, &tls.Config{ServerName: serverName, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // see above
	if err := c.HandshakeContext(t.Context()); err != nil {
		t.Fatalf("TLS: %v", err)
	}
	return c
}
