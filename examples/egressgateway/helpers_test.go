package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/redact"
)

// logs collects what a node logs. Many goroutines write it.
type logs struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// timeout ends a test that would otherwise hang. Nothing waits it out.
func timeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// needIPv6 skips a test on a machine without ::1, and fails it in CI, where a
// skip would pass unnoticed.
func needIPv6(tb testing.TB) {
	tb.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(tb.Context(), "tcp6", "[::1]:0")
	if err == nil {
		_ = l.Close()
		return
	}
	if os.Getenv("CI") != "" {
		tb.Fatalf("no IPv6 loopback address (::1): %v", err)
	}
	tb.Skipf("no IPv6 loopback address (::1), where the fake upstreams listen: %v", err)
}

// start runs a node. Its documents may be an hour old, so that open flows are
// decided again only when something says so, or after the gateway's minute,
// which is longer than a test may take: a test of a cut sees what cut it.
func start(t *testing.T, change func(*Config)) (*Node, *logs) {
	t.Helper()
	needIPv6(t)
	l := &logs{}
	cfg := Config{
		PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: filepath.Join(t.TempDir(), "out"),
		Logger: slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug})),
		times:  timing{accessAge: time.Hour, emergencyAge: time.Hour},
	}
	if change != nil {
		change(&cfg)
	}
	n, err := Start(timeout(t), cfg)
	if err != nil {
		t.Fatalf("start: %v\n%s", err, l)
	}
	t.Cleanup(n.Close)
	return n, l
}

func (n *Node) work(t *testing.T, name string) *workload {
	t.Helper()
	for _, w := range n.workloads {
		if w.name == name {
			return w
		}
	}
	t.Fatalf("no workload %q", name)
	return nil
}

// trusting is a TLS client configuration with the tenant's current bundle.
func trusting(t *testing.T, n *Node, tenant string) *tls.Config {
	t.Helper()
	bundle, err := n.bundle(t.Context(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	return pool(bundle.Certificates())
}

func pool(roots []*x509.Certificate) *tls.Config {
	p := x509.NewCertPool()
	for _, r := range roots {
		p.AddCert(r)
	}
	return &tls.Config{RootCAs: p, MinVersion: tls.VersionTLS12}
}

// proxyClient is a program with HTTPS_PROXY set.
func proxyClient(t *testing.T, n *Node, w *workload, cfg *tls.Config) *http.Client {
	t.Helper()
	c := proxyClientFor(n, w, cfg)
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func proxyClientFor(n *Node, w *workload, cfg *tls.Config) *http.Client {
	proxy := &url.URL{Scheme: "http", User: url.UserPassword(w.name, w.token), Host: n.proxyAddr}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: cfg, DisableKeepAlives: true}}
}

// transparentClient knows nothing about a gateway: it looks names up with its
// network's DNS server and connects to what it is told.
func transparentClient(t *testing.T, w *workload, cfg *tls.Config) *http.Client {
	t.Helper()
	dialer := &net.Dialer{}
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, w.network.dnsAddress)
	}}
	transport := &http.Transport{
		TLSClientConfig: cfg, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			// The final dot keeps the machine's search domains out.
			ips, err := resolver.LookupNetIP(ctx, "ip4", host+".")
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func serviceURL(w *workload, host, path string) string {
	return "https://" + net.JoinHostPort(host, strconv.Itoa(int(w.network.tlsPort))) + path
}

// call sends one request and returns the status and body.
func call(t *testing.T, c *http.Client, method, address, body string) (int, string) {
	t.Helper()
	status, got, err := try(timeout(t), c, method, address, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, address, err)
	}
	return status, got
}

func try(ctx context.Context, c *http.Client, method, address, body string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got), err
}

// audited waits until the audit store has an event that match accepts.
func audited(t *testing.T, n *Node, what string, match func(auditchain.Record) bool) {
	t.Helper()
	ctx := timeout(t)
	for {
		delivered := n.audit.delivered.wait()
		page, err := n.audit.chain.List(ctx, auditchain.ListOptions{Limit: auditchain.MaxListLimit})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(page.Records, match) {
			return
		}
		select {
		case <-delivered:
		case <-ctx.Done():
			t.Fatalf("no audit event: %s", what)
		}
	}
}

// ended reports a record of how a request ended. A response that the client got
// in full is recorded as gateway.cancel, not gateway.end, when the client hangs
// up before the gateway is done with it, so a test that reads a whole response
// waits for either.
func ended(r auditchain.Record) bool {
	return r.Event.Action == "gateway.end" || r.Event.Action == "gateway.cancel"
}

func action(name string) func(auditchain.Record) bool {
	return func(r auditchain.Record) bool { return r.Event.Action == name }
}

// onPage posts a form of the page as a browser on the same origin does, and
// returns the status and the page.
func onPage(t *testing.T, n *Node, path string, form url.Values) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(timeout(t), http.MethodPost, n.pageURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", n.pageURL)
	resp, err := pageClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(page)
}

func pageClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func getPage(t *testing.T, n *Node) string {
	t.Helper()
	status, page := call(t, pageClient(t), http.MethodGet, n.pageURL+"/", "")
	if status != http.StatusOK {
		t.Fatalf("page: %d %s", status, page)
	}
	return page
}

func withToken(token string) func(*Config) {
	return func(c *Config) { c.FollowerToken = redact.NewSecret(token) }
}
