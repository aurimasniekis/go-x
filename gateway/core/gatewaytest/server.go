package gatewaytest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// The names an [Upstream] answers to.
const (
	Host      = "api.example.com"
	OtherHost = "other.example.com"
)

// Upstream is a test server on loopback that answers under [Host] and
// [OtherHost], over plain HTTP and over TLS with HTTP/2.
type Upstream struct {
	plain, secure *httptest.Server
}

// NewUpstream starts an Upstream that serves handler, and closes it when the
// test ends.
func NewUpstream(tb testing.TB, handler http.Handler) *Upstream {
	tb.Helper()
	u := &Upstream{plain: httptest.NewServer(handler), secure: httptest.NewUnstartedServer(handler)}
	u.secure.EnableHTTP2 = true
	u.secure.StartTLS()
	tb.Cleanup(func() {
		u.plain.Close()
		u.secure.Close()
	})
	return u
}

// URL returns the https URL of path on [Host].
func (u *Upstream) URL(path string) string { return "https://" + u.TLSAddr() + path }

// PlainURL returns the http URL of path on [Host].
func (u *Upstream) PlainURL(path string) string { return "http://" + u.Addr() + path }

// TLSAddr returns Host and the port of the TLS server.
func (u *Upstream) TLSAddr() string { return net.JoinHostPort(Host, port(u.secure)) }

// Addr returns Host and the port of the plain server.
func (u *Upstream) Addr() string { return net.JoinHostPort(Host, port(u.plain)) }

// Pool returns the pool that verifies the TLS server.
func (u *Upstream) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(u.secure.Certificate())
	return pool
}

// Options returns the options that let a gateway reach the Upstream: its names
// resolve to loopback, loopback is allowed and its certificate is trusted.
func (u *Upstream) Options() []gateway.Option {
	return []gateway.Option{
		gateway.WithResolver(Resolver{Host: {loopback()}, OtherHost: {loopback()}}),
		gateway.WithNetPolicy(netpolicy.Policy{
			AllowPrefixes: []netip.Prefix{netip.PrefixFrom(loopback(), 32)},
			ExtraRoots:    []*x509.Certificate{u.secure.Certificate()},
		}),
	}
}

func loopback() netip.Addr { return netip.AddrFrom4([4]byte{127, 0, 0, 1}) }

func port(s *httptest.Server) string {
	_, p, _ := net.SplitHostPort(s.Listener.Addr().String())
	return p
}

// Resolver resolves names from a table.
type Resolver map[string][]netip.Addr

// LookupNetIP implements gateway.Resolver.
func (r Resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	addrs, ok := r[strings.TrimSuffix(host, ".")]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addrs, nil
}

// Server is a gateway serving on loopback.
type Server struct {
	URL string
}

// NewServer serves g and, when the test ends, shuts it down.
func NewServer(tb testing.TB, g *gateway.Gateway) *Server {
	tb.Helper()
	s := httptest.NewServer(g)
	tb.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // cut what a test left open
		_ = g.Shutdown(ctx)
		s.Close()
	})
	return &Server{URL: s.URL}
}

// Addr returns the host and port of the proxy.
func (s *Server) Addr() string { return strings.TrimPrefix(s.URL, "http://") }

// Client returns a client that uses the proxy as user (see [Authenticator]),
// or without credentials when user is empty, and that trusts roots. Roots is
// usually [CA.Pool] for inspected connections and [Upstream.Pool] for tunnels.
// It follows no redirects, and its connections are closed when the test ends.
func (s *Server) Client(tb testing.TB, user string, roots *x509.CertPool) *http.Client {
	tb.Helper()
	proxy, err := url.Parse(s.URL)
	if err != nil {
		tb.Fatalf("gatewaytest: proxy URL: %v", err)
	}
	if user != "" {
		proxy.User = url.UserPassword(user, user)
	}
	transport := &http.Transport{
		Proxy:             http.ProxyURL(proxy),
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}
	tb.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
