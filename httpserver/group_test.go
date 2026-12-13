package httpserver_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
)

const loopback = "127.0.0.1:0"

func text(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	})
}

// start runs g in the background and returns a channel with Run's result.
func start(ctx context.Context, t *testing.T, g *httpserver.Group) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	return done
}

func get(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, string(b)
}

func TestGroupServesAndStops(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	g := &httpserver.Group{Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	g.Add("public", httpserver.New(text("public"), httpserver.Config{Addr: loopback}))
	g.Add("admin", httpserver.New(text("admin"), httpserver.Config{Addr: loopback}))
	if g.Addr("public") != nil {
		t.Error("Addr before Listen should be nil")
	}
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	if g.Addr("missing") != nil {
		t.Error("Addr of an unknown server should be nil")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, g)
	for _, name := range []string{"public", "admin"} {
		code, body := get(t, http.DefaultClient, "http://"+g.Addr(name).String()+"/")
		if code != http.StatusOK || body != name {
			t.Errorf("%s: got %d %q", name, code, body)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	for _, want := range []string{"http server serving", "server=public", "server=admin", "http servers shutting down"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
	if _, err := net.Dial("tcp", g.Addr("public").String()); err == nil { //nolint:noctx // a refused dial is the assertion
		t.Error("listener still accepts after Run returned")
	}
	if err := g.Run(t.Context()); !errors.Is(err, httpserver.ErrStarted) {
		t.Errorf("second Run = %v, want ErrStarted", err)
	}
	if err := g.Listen(t.Context()); !errors.Is(err, httpserver.ErrStarted) {
		t.Errorf("Listen after Run = %v, want ErrStarted", err)
	}
}

func TestGroupRunBindsUnlistened(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	g.Add("a", httpserver.New(text("a"), httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.Add("b", httpserver.New(text("b"), httpserver.Config{Addr: loopback})) // added after Listen
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, &g)
	var addr net.Addr
	for addr == nil { // Run binds b; poll the group, not the clock
		runtime.Gosched()
		addr = g.Addr("b")
	}
	if _, body := get(t, http.DefaultClient, "http://"+addr.String()+"/"); body != "b" {
		t.Errorf("body = %q", body)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestGroupEmpty(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	if err := g.Listen(t.Context()); !errors.Is(err, httpserver.ErrNoServers) {
		t.Errorf("Listen = %v", err)
	}
	if err := g.Run(t.Context()); !errors.Is(err, httpserver.ErrNoServers) {
		t.Errorf("Run = %v", err)
	}
}

func TestGroupListenError(t *testing.T) {
	t.Parallel()
	var lc net.ListenConfig
	taken, err := lc.Listen(t.Context(), "tcp", loopback)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })

	newGroup := func() *httpserver.Group {
		g := &httpserver.Group{}
		g.Add("free", httpserver.New(nil, httpserver.Config{Addr: loopback}))
		g.Add("taken", httpserver.New(nil, httpserver.Config{Addr: taken.Addr().String()}))
		return g
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		se, ok := errors.AsType[*httpserver.ServerError](err)
		if !ok || se.Server != "taken" || se.Op != httpserver.OpListen {
			t.Fatalf("err = %v, want a listen ServerError for taken", err)
		}
		if !strings.HasPrefix(err.Error(), "httpserver: listen \"taken\": ") {
			t.Errorf("message = %q", err.Error())
		}
	}

	t.Run("Listen", func(t *testing.T) {
		t.Parallel()
		g := newGroup()
		check(t, g.Listen(t.Context()))
		if g.Addr("free") != nil {
			t.Error("the listener bound before the failure was kept")
		}
	})
	t.Run("Run", func(t *testing.T) {
		t.Parallel()
		g := newGroup()
		check(t, g.Run(t.Context()))
		if err := g.Run(t.Context()); !errors.Is(err, httpserver.ErrStarted) {
			t.Errorf("Run after a failed Run = %v, want ErrStarted", err)
		}
	})
}

func TestGroupDrainsInFlightRequests(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		if err := r.Context().Err(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "finished")
	})
	g := &httpserver.Group{ShutdownTimeout: -1} // wait without limit
	g.Add("api", httpserver.New(slow, httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, g)

	type result struct {
		code int
		body string
	}
	res := make(chan result, 1)
	go func() {
		code, body := get(t, http.DefaultClient, "http://"+g.Addr("api").String()+"/")
		res <- result{code, body}
	}()
	<-entered
	cancel() // the request must survive the canceled run context
	select {
	case err := <-done:
		t.Fatalf("Run returned %v with a request in flight", err)
	default:
	}
	close(release)
	if r := <-res; r.code != http.StatusOK || r.body != "finished" {
		t.Errorf("response = %d %q, want 200 finished", r.code, r.body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDraining(t *testing.T) {
	t.Parallel()
	if ch := httpserver.Draining(t.Context()); ch != nil {
		t.Error("Draining outside a group should be nil")
	}
	type key struct{}
	entered := make(chan struct{})
	stream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(key{}) != "run value" {
			http.Error(w, "run context value missing", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "event 1\n")
		_ = http.NewResponseController(w).Flush()
		close(entered)
		select {
		case <-httpserver.Draining(r.Context()):
			_, _ = io.WriteString(w, "bye\n")
		case <-r.Context().Done():
		}
	})
	var g httpserver.Group
	g.Add("events", httpserver.New(stream, httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "run value"))
	done := start(ctx, t, &g)
	body := make(chan string, 1)
	go func() {
		_, b := get(t, http.DefaultClient, "http://"+g.Addr("events").String()+"/")
		body <- b
	}()
	<-entered
	cancel()
	if got := <-body; got != "event 1\nbye\n" {
		t.Errorf("body = %q", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestGroupShutdownTimeout(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	handlerErr := make(chan error, 1)
	stuck := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done() // ignores Draining
		handlerErr <- r.Context().Err()
	})
	g := &httpserver.Group{ShutdownTimeout: time.Millisecond}
	g.Add("stuck", httpserver.New(stuck, httpserver.Config{Addr: loopback}))
	g.Add("idle", httpserver.New(nil, httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, g)
	go func() {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+g.Addr("stuck").String()+"/", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-entered
	cancel()
	err := <-done
	se, ok := errors.AsType[*httpserver.ServerError](err)
	if !ok || se.Server != "stuck" || se.Op != httpserver.OpShutdown || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run = %v, want a shutdown deadline ServerError for stuck", err)
	}
	if herr := <-handlerErr; !errors.Is(herr, context.Canceled) {
		t.Errorf("handler context error = %v, want canceled", herr)
	}
}

func TestGroupBaseContextPrecedence(t *testing.T) {
	t.Parallel()
	type key struct{}
	seen := make(chan string, 1)
	canceled := make(chan error, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- fmt.Sprint(r.Context().Value(key{}))
		<-r.Context().Done()
		canceled <- r.Context().Err()
	})
	userCtx, cancelUser := context.WithCancel(context.WithValue(context.Background(), key{}, "user"))
	defer cancelUser()
	srv := httpserver.New(h, httpserver.Config{Addr: loopback})
	srv.BaseContext = func(net.Listener) context.Context { return userCtx }
	var g httpserver.Group
	g.Add("api", srv)
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	runCtx, cancelRun := context.WithCancel(context.WithValue(t.Context(), key{}, "run"))
	defer cancelRun()
	done := start(runCtx, t, &g)

	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+g.Addr("api").String()+"/", nil)
		if err != nil {
			return
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	// The server's own context wins over Run's for the same key.
	if v := <-seen; v != "user" {
		t.Errorf("request value = %q, want %q (the server's BaseContext wins)", v, "user")
	}
	// Ending the server's own context cancels the request while Run keeps going.
	cancelUser()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Errorf("request context error = %v, want canceled after the BaseContext ends", err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned %v after only the BaseContext ended", err)
	default:
	}
	cancelRun()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-reqDone
}

func TestGroupListenHoldsPortUntilRun(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	g.Add("api", httpserver.New(text("ok"), httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	addr := g.Addr("api").String()
	var lc net.ListenConfig
	if ln, err := lc.Listen(t.Context(), "tcp", addr); err == nil {
		_ = ln.Close()
		t.Fatal("address is free after Listen: Listen should keep it bound until Run")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, &g)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ln, err := lc.Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("address still bound after Run returned: %v", err)
	}
	_ = ln.Close()
}

func TestGroupComposesBaseContext(t *testing.T) {
	t.Parallel()
	type userKey struct{}
	type runKey struct{}
	got := make(chan string, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		got <- fmt.Sprint(ctx.Value(userKey{}), " ", ctx.Value(runKey{}), " ", httpserver.Draining(ctx) != nil)
		_, _ = io.WriteString(w, "ok")
	})
	srv := httpserver.New(h, httpserver.Config{Addr: loopback})
	srv.BaseContext = func(net.Listener) context.Context {
		return context.WithValue(context.Background(), userKey{}, "user")
	}
	var g httpserver.Group
	g.Add("api", srv)
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), runKey{}, "run"))
	done := start(ctx, t, &g)
	get(t, http.DefaultClient, "http://"+g.Addr("api").String()+"/")
	if v := <-got; v != "user run true" {
		t.Errorf("request context = %q, want %q", v, "user run true")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// errCloseListener closes its listener but reports an error, so Shutdown
// fails with an error that is not a deadline.
type errCloseListener struct {
	net.Listener
	err    error
	closed chan struct{}
	once   sync.Once
}

func (l *errCloseListener) Close() error {
	_ = l.Listener.Close()
	l.once.Do(func() { close(l.closed) })
	return l.err
}

// TestGroupShutdownErrorWhenShutdownBeatsServe covers a server that is shut
// down before Serve registers its listener: http.Server.Shutdown then sees
// no listener, and the listener's close error must still reach Run.
func TestGroupShutdownErrorWhenShutdownBeatsServe(t *testing.T) {
	t.Parallel()
	var lc net.ListenConfig
	inner, err := lc.Listen(t.Context(), "tcp", loopback)
	if err != nil {
		t.Fatal(err)
	}
	errClose := errors.New("close: broken")
	bad := &errCloseListener{Listener: inner, err: errClose, closed: make(chan struct{})}
	srv := httpserver.New(nil, httpserver.Config{})
	if err := srv.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	g := &httpserver.Group{}
	g.AddListener("bad", srv, bad)
	err = g.Run(t.Context())
	se, ok := errors.AsType[*httpserver.ServerError](err)
	if !ok || se.Server != "bad" || se.Op != httpserver.OpShutdown || !errors.Is(err, errClose) {
		t.Errorf("Run = %v, want a shutdown ServerError for bad wrapping %v", err, errClose)
	}
}

func TestGroupShutdownErrorKeepsOtherRequests(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	draining := make(chan struct{})
	release := make(chan struct{})
	ctxErr := make(chan error, 1)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-httpserver.Draining(r.Context())
		close(draining)
		<-release
		ctxErr <- r.Context().Err()
		_, _ = io.WriteString(w, "finished")
	})
	var lc net.ListenConfig
	inner, err := lc.Listen(t.Context(), "tcp", loopback)
	if err != nil {
		t.Fatal(err)
	}
	errClose := errors.New("close: broken")
	bad := &errCloseListener{Listener: inner, err: errClose, closed: make(chan struct{})}
	g := &httpserver.Group{ShutdownTimeout: -1}
	g.Add("slow", httpserver.New(slow, httpserver.Config{Addr: loopback}))
	g.AddListener("bad", httpserver.New(nil, httpserver.Config{}), bad)
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, g)
	body := make(chan string, 1)
	go func() {
		_, b := get(t, http.DefaultClient, "http://"+g.Addr("slow").String()+"/")
		body <- b
	}()
	<-entered
	cancel()
	<-draining
	<-bad.closed
	for range 1000 { // let bad's failed Shutdown finish its error handling
		runtime.Gosched()
	}
	close(release)
	if err := <-ctxErr; err != nil {
		t.Errorf("request context error = %v, want nil: another server's shutdown error canceled it", err)
	}
	if b := <-body; b != "finished" {
		t.Errorf("body = %q, want finished", b)
	}
	err = <-done
	se, ok := errors.AsType[*httpserver.ServerError](err)
	if !ok || se.Server != "bad" || se.Op != httpserver.OpShutdown || !errors.Is(err, errClose) {
		t.Fatalf("Run = %v, want a shutdown ServerError for bad", err)
	}
}

// failingListener fails every Accept, as a broken socket would.
type failingListener struct{ err error }

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (failingListener) Close() error                { return nil }
func (failingListener) Addr() net.Addr              { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestGroupServeFailureStopsOthers(t *testing.T) {
	t.Parallel()
	errAccept := errors.New("accept: broken")
	var g httpserver.Group
	g.Add("ok", httpserver.New(text("ok"), httpserver.Config{Addr: loopback}))
	g.AddListener("broken", httpserver.New(nil, httpserver.Config{}), failingListener{err: errAccept})
	err := g.Run(t.Context()) // returns without ctx being canceled
	se, ok := errors.AsType[*httpserver.ServerError](err)
	if !ok || se.Server != "broken" || se.Op != httpserver.OpServe || !errors.Is(err, errAccept) {
		t.Fatalf("Run = %v, want a serve ServerError for broken", err)
	}
}

func TestGroupServerShutdownStopsGroup(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	a := httpserver.New(nil, httpserver.Config{Addr: loopback})
	g.Add("a", a)
	g.Add("b", httpserver.New(nil, httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	done := start(t.Context(), t, &g)
	// Whether or not Serve has started yet, it returns ErrServerClosed once
	// the server is shut down, so this needs no synchronization with Run.
	if err := a.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
}

func TestGroupAddListenerPipe(t *testing.T) {
	t.Parallel()
	ln := newPipeListener()
	var g httpserver.Group
	g.AddListener("pipe", httpserver.New(text("over a pipe"), httpserver.Config{}), ln)
	if g.Addr("pipe") != ln.Addr() {
		t.Error("Addr should report the given listener's address")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, &g)
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return ln.dial(ctx) },
	}}
	if _, body := get(t, client, "http://pipe/"); body != "over a pipe" {
		t.Errorf("body = %q", body)
	}
	client.CloseIdleConnections()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// pipeListener is a net.Listener whose connections are net.Pipe ends.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*pipeListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func TestGroupTLS(t *testing.T) {
	t.Parallel()
	cert, pool := selfSigned(t)
	var g httpserver.Group
	g.Add("secure", httpserver.New(text("secret"),
		httpserver.Config{Addr: loopback, TLS: &tls.Config{Certificates: []tls.Certificate{cert}}}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, &g)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	if _, body := get(t, client, "https://"+g.Addr("secure").String()+"/"); body != "secret" {
		t.Errorf("body = %q", body)
	}
	client.CloseIdleConnections()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestGroupTLSWithoutCertificate(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	g.Add("nocert", httpserver.New(nil, httpserver.Config{Addr: loopback, TLS: &tls.Config{MinVersion: tls.VersionTLS12}}))
	err := g.Run(t.Context())
	if se, ok := errors.AsType[*httpserver.ServerError](err); !ok || se.Op != httpserver.OpServe {
		t.Fatalf("Run = %v, want a serve ServerError", err)
	}
}

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Unix(1<<32, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func TestGroupAddPanics(t *testing.T) {
	t.Parallel()
	srv := httpserver.New(nil, httpserver.Config{Addr: loopback})
	tests := []struct {
		name string
		add  func(g *httpserver.Group)
	}{
		{name: "empty name", add: func(g *httpserver.Group) { g.Add("", srv) }},
		{name: "nil server", add: func(g *httpserver.Group) { g.Add("x", nil) }},
		{name: "duplicate name", add: func(g *httpserver.Group) { g.Add("x", srv); g.Add("x", srv) }},
		{name: "nil listener", add: func(g *httpserver.Group) { g.AddListener("x", srv, nil) }},
		{name: "after Run", add: func(g *httpserver.Group) {
			g.Add("x", httpserver.New(nil, httpserver.Config{Addr: loopback}))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_ = g.Run(ctx)
			g.Add("y", srv)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			tt.add(&httpserver.Group{})
		})
	}
}

func TestGroupConcurrentAddr(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	g.Add("a", httpserver.New(nil, httpserver.Config{Addr: loopback}))
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, &g)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for g.Addr("a") == nil { // races with Run's binding under -race
				runtime.Gosched()
			}
		})
	}
	wg.Wait()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
