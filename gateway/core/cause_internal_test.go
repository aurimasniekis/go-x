package gateway

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// stagedContext is a connection flow's context whose cancellation the test
// takes apart. A context closes Done and then reaches what is derived from it
// one by one, running the functions registered with context.AfterFunc in
// between. cut runs the one registered last, the connection's teardown, and
// nothing else: Done stays open, so nothing derived has heard of the cut.
type stagedContext struct {
	context.Context //nolint:containedctx // it is one

	done  chan struct{}
	mu    sync.Mutex
	err   error
	funcs []*func()
}

func (c *stagedContext) Done() <-chan struct{} { return c.done }

func (c *stagedContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// AfterFunc is what the context package calls instead of starting a goroutine.
func (c *stagedContext) AfterFunc(f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := &f
	c.funcs = append(c.funcs, p)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		stopped := *p != nil
		*p = nil
		return stopped
	}
}

func (c *stagedContext) cut(cause error) {
	c.mu.Lock()
	c.err = cause
	var last func()
	for i := len(c.funcs) - 1; i >= 0 && last == nil; i-- {
		if p := c.funcs[i]; *p != nil {
			last, *p = *p, nil
		}
	}
	c.mu.Unlock()
	last()
}

// A connection that is cut must not be ended before the requests in it are cut:
// each would take the end of the connection for its client leaving.
func TestACutConnectionCutsItsRequestsFirst(t *testing.T) {
	t.Parallel()
	for name, h2 := range map[string]bool{"HTTP/2": true, "HTTP/1.1": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testCutConnection(t, h2)
		})
	}
}

func testCutConnection(t *testing.T, h2 bool) {
	t.Helper()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(target.Port(), 10, 16)
	if err != nil {
		t.Fatal(err)
	}

	// The same self-signed certificate serves the gateway's side.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}

	ended := make(chan Summary, 10)
	g, err := New(
		WithDecider(DeciderFunc(func(context.Context, Operation, bool) (Verdict, error) {
			return Verdict{Allow: true}, nil
		})),
		WithCertificates(certificatesFunc(func() *tls.Certificate { return certificate })),
		WithIPLiterals(),
		WithNetPolicy(netpolicy.Policy{
			AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			ExtraRoots:    []*x509.Certificate{upstream.Certificate()},
		}),
		WithObserver(func(s Summary) { ended <- s }),
	)
	if err != nil {
		t.Fatal(err)
	}

	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	ctx := &stagedContext{Context: context.Background(), done: make(chan struct{})}
	served := make(chan struct{})
	go func() {
		defer close(served)
		c, err := l.Accept()
		if err != nil {
			return
		}
		f := &flow{id: "flw_connection", ctx: ctx, cancel: func(error) {}}
		info := &flowInfo{identity: Identity{ID: "a"}}
		info.op = Operation{Identity: info.identity, Protocol: ProtocolConnect, Host: "127.0.0.1", Port: uint16(port)}
		g.serveInspected(&connFront{conn: c}, info, f, authority{host: "127.0.0.1", port: uint16(port), ip: true})
	}()

	roots := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(leaf)
	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: h2,
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, l.Addr().String())
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if (resp.ProtoMajor == 2) != h2 {
		t.Fatalf("got %s", resp.Proto)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, len("first"))); err != nil {
		t.Fatal(err)
	}

	ctx.cut(errRevoked)
	// The connection's own record can come before or after the stream's.
	timeout := time.After(10 * time.Second)
	for waiting := true; waiting; {
		select {
		case s := <-ended:
			waiting = s.Operation.Protocol != ProtocolHTTP
			if !waiting && s.Code != "revoked" {
				t.Errorf("the stream ended with %q, want %q", s.Code, "revoked")
			}
		case <-timeout:
			t.Error("the stream did not end")
			waiting = false
		}
	}
	// The rest of the cancellation.
	close(ctx.done)
	<-served
}

// certificatesFunc gives one certificate for every host.
type certificatesFunc func() *tls.Certificate

func (f certificatesFunc) Certificate(context.Context, string, string) (*tls.Certificate, error) {
	return f(), nil
}

// frontFunc is a front whose client cannot be taken over.
type frontFunc func() (net.Conn, error)

func (frontFunc) write(*refusal)              {}
func (f frontFunc) accept() (net.Conn, error) { return f() }

// A client that cannot be taken over because the flow was cut is not one that
// left.
func TestACutWhileTheClientIsTakenOver(t *testing.T) {
	t.Parallel()
	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	to, err := parseAuthority(l.Addr().String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	serve := map[string]func(g *Gateway, c front, info *flowInfo, f *flow){
		"tunnel": func(g *Gateway, c front, info *flowInfo, f *flow) { g.serveTunnel(c, info, f, to, decision{}) },
		"inspected": func(g *Gateway, c front, info *flowInfo, f *flow) {
			g.serveInspected(c, info, f, to)
		},
	}
	for name, run := range serve {
		for _, want := range []string{"revoked", "client_gone"} {
			t.Run(name+" "+want, func(t *testing.T) {
				t.Parallel()
				var got Summary
				g, err := New(
					WithCertificates(certificatesFunc(func() *tls.Certificate { return &tls.Certificate{} })),
					WithIPLiterals(),
					WithNetPolicy(netpolicy.Policy{
						AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
					}),
					WithObserver(func(s Summary) { got = s }),
				)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				client := frontFunc(func() (net.Conn, error) {
					if want == "revoked" {
						cancel(errRevoked)
					}
					return nil, net.ErrClosed
				})
				run(g, client, &flowInfo{}, &flow{ctx: ctx, cancel: cancel})
				if got.Code != want {
					t.Errorf("ended with %q, want %q", got.Code, want)
				}
			})
		}
	}
}

// takeover is a ResponseWriter whose connection cannot be taken over, or is
// closed once it has been.
type takeover struct {
	*httptest.ResponseRecorder
	hijack error
}

func (w takeover) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.hijack != nil {
		return nil, nil, w.hijack
	}
	c, peer := net.Pipe()
	_, _ = peer.Close(), c.Close()
	return c, bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c)), nil
}

type switched struct{ io.Reader }

func (switched) Write(p []byte) (int, error) { return len(p), nil }
func (switched) Close() error                { return nil }

// A WebSocket that is cut while its client is taken over ends with the cause of
// the cut.
func TestACutWhileAWebSocketIsTakenOver(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cause  error
		hijack error
		want   string
	}{
		"cut, no take-over":    {errRevoked, http.ErrHijacked, "revoked"},
		"cut, closed":          {errRevoked, nil, "revoked"},
		"no take-over":         {nil, http.ErrHijacked, "upstream_error"},
		"the client is closed": {nil, nil, "client_gone"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got Summary
			g, err := New(WithObserver(func(s Summary) { got = s }))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if tt.cause != nil {
				cancel(tt.cause)
			}
			resp := &http.Response{
				Header: http.Header{"Upgrade": {"websocket"}},
				Body:   switched{strings.NewReader("")},
			}
			g.upgrade(takeover{httptest.NewRecorder(), tt.hijack}, resp, &flowInfo{}, &flow{ctx: ctx, cancel: cancel},
				&clientConn{stop: func() {}}, func(http.Header) {})
			if got.Code != tt.want {
				t.Errorf("ended with %q, want %q", got.Code, tt.want)
			}
		})
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A response that is over its limit when the flow has been cut ends with the
// cause of the cut.
func TestACutResponseOverItsLimit(t *testing.T) {
	t.Parallel()
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(readerFunc(func(p []byte) (int, error) {
		cancel(errRevoked)
		return len(p), nil
	}))}
	w := httptest.NewRecorder()
	conn := &clientConn{rc: http.NewResponseController(w)}
	_, code := g.respond(w, resp, &flow{ctx: ctx, cancel: cancel}, conn, HeaderTransform{}, nil, 4)
	if code != "revoked" {
		t.Errorf("ended with %q", code)
	}
}

// What the upstream does after the last byte of a stated length cuts nothing
// for a client that can tell by the length, and a response it has to be told
// the end of is not complete. HTTP/2 can close the stream of a HEAD response
// before its flush returns.
func TestWhenAResponseIsWhole(t *testing.T) {
	t.Parallel()
	broken := func() io.ReadCloser {
		sent := false
		return io.NopCloser(readerFunc(func(p []byte) (int, error) {
			if sent {
				return 0, io.ErrUnexpectedEOF
			}
			sent = true
			return copy(p, "ok"), nil
		}))
	}
	tests := map[string]struct {
		http1  bool
		head   bool
		length string
		limit  int64
		cause  error
		failed error
		want   string
	}{
		"http1, stated length":    {http1: true, length: "2", limit: 100},
		"http1, longer length":    {http1: true, length: "3", limit: 100, want: "upstream_error"},
		"http1, no length":        {http1: true, limit: 100, want: "upstream_error"},
		"http2, stated length":    {length: "2", limit: 100, want: "upstream_error"},
		"http2 HEAD, closed":      {head: true, limit: -1, failed: io.ErrClosedPipe},
		"http2 HEAD, left":        {head: true, limit: -1, failed: io.ErrClosedPipe, cause: context.Canceled},
		"http2 HEAD, cut":         {head: true, limit: -1, failed: io.ErrClosedPipe, cause: errRevoked, want: "revoked"},
		"http2 bodiless, closed":  {limit: -1, failed: io.ErrClosedPipe, want: "client_gone"},
		"http1 HEAD, not flushed": {http1: true, head: true, limit: -1, failed: io.ErrClosedPipe, want: "client_gone"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, err := New()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: broken()}
			if tt.length != "" {
				resp.Header.Set("Content-Length", tt.length)
			}
			w := &flushFails{ResponseRecorder: httptest.NewRecorder(), err: tt.failed}
			if tt.cause != nil {
				// The flow ends while the headers are being flushed.
				w.flushed = func() { cancel(tt.cause) }
			}
			conn := &clientConn{rc: http.NewResponseController(w), http1: tt.http1, head: tt.head}
			_, code := g.respond(w, resp, &flow{ctx: ctx, cancel: cancel}, conn, HeaderTransform{}, nil, tt.limit)
			if code != tt.want {
				t.Errorf("ended with %q, want %q", code, tt.want)
			}
		})
	}
}

// flushFails is a recorder whose flush can fail.
type flushFails struct {
	*httptest.ResponseRecorder
	err     error
	flushed func()
}

func (w *flushFails) FlushError() error {
	if w.flushed != nil {
		w.flushed()
	}
	return w.err
}

// The end of a response that is not whole is held back from a flow that has
// ended, also when the cut has not reached the connection yet.
func TestCompleteAfterTheFlowEnded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c := &clientConn{}
	cancel()
	if c.complete(ctx, false) || c.done {
		t.Error("a response without its end is complete")
	}
	if !c.complete(ctx, true) || !c.done {
		t.Error("a whole response is not complete")
	}
}
