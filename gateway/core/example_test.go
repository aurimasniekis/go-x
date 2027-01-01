package gateway_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// exampleProxy serves a gateway in front of an upstream on loopback, and
// returns a client of it. A real gateway keeps the default address rules, and
// its Authenticator checks something secret.
func exampleProxy(decide gateway.DeciderFunc) (client *http.Client, upstreamURL string, g *gateway.Gateway, stop func()) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello from "+r.URL.Path) //nolint:gosec // plain text to a test client
	}))
	g, err := gateway.New(
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(
			func(context.Context, *http.Request) (gateway.Identity, error) {
				return gateway.Identity{ID: "build-42"}, nil
			})),
		gateway.WithDecider(decide),
		// Only for this example: the upstream is on loopback.
		gateway.WithIPLiterals(),
		gateway.WithNetPolicy(netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}),
	)
	if err != nil {
		panic(err)
	}
	server := httptest.NewServer(g)
	proxy, err := url.Parse(server.URL)
	if err != nil {
		panic(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	return &http.Client{Transport: transport}, upstream.URL, g, func() {
		transport.CloseIdleConnections()
		_ = g.Shutdown(context.Background())
		server.Close()
		upstream.Close()
	}
}

func fetch(client *http.Client, method, url string) {
	req, err := http.NewRequestWithContext(context.Background(), method, url, nil)
	if err != nil {
		panic(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println("error")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		fmt.Println("cut")
		return
	}
	fmt.Printf("%d %s\n", resp.StatusCode, body)
}

// A gateway decides each request and sends upstream what it judged.
func Example() {
	client, upstream, _, stop := exampleProxy(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		if op.Method != http.MethodGet {
			return gateway.Verdict{Reason: "read only"}, nil
		}
		return gateway.Verdict{Allow: true}, nil
	})
	defer stop()

	fetch(client, http.MethodGet, upstream+"/docs")
	fetch(client, http.MethodDelete, upstream+"/docs")
	// Output:
	// 200 hello from /docs
	// 403 {"code":"denied","message":"read only"}
}

// issuer is a Certificates with one certificate. A real gateway issues one per
// host from its own authority.
type issuer struct{ certificate *tls.Certificate }

func (i issuer) Certificate(context.Context, string, string) (*tls.Certificate, error) {
	return i.certificate, nil
}

// An https client asks for a connection first, which the Decider must allow
// before any request inside it can be decided.
func Example_https() {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello from "+r.URL.Path) //nolint:gosec // plain text to a test client
	}))
	defer upstream.Close()
	// The certificate of the test server stands in for both authorities here.
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())

	g, err := gateway.New(
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(
			func(context.Context, *http.Request) (gateway.Identity, error) {
				return gateway.Identity{ID: "build-42"}, nil
			})),
		gateway.WithDecider(gateway.DeciderFunc(
			func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				if op.Protocol == gateway.ProtocolConnect {
					// Allowing an inspected connection allows no request.
					return gateway.Verdict{Allow: op.WillInspect}, nil
				}
				return gateway.Verdict{Allow: op.Method == http.MethodGet, Reason: "read only"}, nil
			})),
		gateway.WithCertificates(issuer{&upstream.TLS.Certificates[0]}),
		// Only for this example: the upstream is on loopback.
		gateway.WithIPLiterals(),
		gateway.WithNetPolicy(netpolicy.Policy{
			AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			ExtraRoots:    []*x509.Certificate{upstream.Certificate()},
		}),
	)
	if err != nil {
		panic(err)
	}
	server := httptest.NewServer(g)
	defer server.Close()
	defer func() { _ = g.Shutdown(context.Background()) }()

	proxy, err := url.Parse(server.URL)
	if err != nil {
		panic(err)
	}
	transport := &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	fetch(client, http.MethodGet, upstream.URL+"/docs")
	fetch(client, http.MethodDelete, upstream.URL+"/docs")
	// Output:
	// 200 hello from /docs
	// 403 {"code":"denied","message":"read only"}
}

// Invalidate decides open flows again; new requests always see the current
// policy.
func ExampleGateway_Invalidate() {
	allow := true
	client, upstream, g, stop := exampleProxy(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: allow}, nil
	})
	defer stop()

	fetch(client, http.MethodGet, upstream+"/a")
	allow = false // in a real program the Decider reads a snapshot safely
	g.Invalidate()
	fetch(client, http.MethodGet, upstream+"/a")
	// Output:
	// 200 hello from /a
	// 403 {"code":"denied","message":"the request is not allowed"}
}

// Disconnect cuts what an identity has open, once it is revoked.
func ExampleGateway_Disconnect() {
	client, upstream, g, stop := exampleProxy(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: true}, nil
	})
	defer stop()

	fetch(client, http.MethodGet, upstream+"/a")
	// Nothing is open any more, so nothing is cut.
	fmt.Println(g.Disconnect("build-42"), "flows cut")
	// Output:
	// 200 hello from /a
	// 0 flows cut
}

// Shutdown waits for every flow, tunnels included.
func ExampleGateway_Shutdown() {
	client, upstream, g, stop := exampleProxy(nil)
	defer stop()

	err := g.Shutdown(context.Background())
	fmt.Println(err, g.Stats().Flows)
	fetch(client, http.MethodGet, upstream+"/a")
	// Output:
	// <nil> 0
	// 503 {"code":"shutting_down","message":"the gateway is shutting down"}
}

// Routes name the operations a Decider knows; anything else stays unnamed.
func ExampleNewRouteClassifier() {
	classifier, err := gateway.NewRouteClassifier([]gateway.Route{
		{Host: "api.example.com", Method: "GET", Path: "/repos/{owner}/{repo}", Name: "repository.read"},
	})
	if err != nil {
		panic(err)
	}
	name, resource, ok := classifier.Classify(gateway.Operation{
		Protocol: gateway.ProtocolHTTP, Scheme: "https", Host: "api.example.com", Port: 443,
		Method: "GET", Path: "/repos/alice/demo",
	})
	fmt.Println(name, resource, ok)
	// Output: repository.read map[owner:alice repo:demo] true
}

// HostList names the destinations that may be tunneled although the default
// mode inspects everything.
func ExampleHostList() {
	excepted, err := gateway.HostList("pinned.example.com:443", "*.ssh.example.com:22")
	if err != nil {
		panic(err)
	}
	g, err := gateway.New(gateway.WithTunnelExceptions(excepted))
	if err != nil {
		panic(err)
	}
	fmt.Println(g.Stats().Flows)
	fmt.Println(excepted(gateway.Operation{Host: "git.ssh.example.com", Port: 22}))
	fmt.Println(excepted(gateway.Operation{Host: "example.com", Port: 443}))
	_, err = gateway.HostList("example.com")
	fmt.Println(errors.Is(err, gateway.ErrInvalidOption))
	// Output:
	// 0
	// true
	// false
	// true
}
