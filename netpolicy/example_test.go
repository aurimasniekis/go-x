package netpolicy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// The zero Policy is the safe default for URLs an attacker may choose:
// https only, public addresses only. Check a URL before fetching it, and
// branch on the sentinel errors to tell the user what was wrong.
func Example() {
	var p netpolicy.Policy

	for _, raw := range []string{
		"https://idp.example.com/.well-known/openid-configuration",
		"http://idp.example.com/",
		"https://169.254.169.254/latest/meta-data/",
		"https://user:pw@idp.example.com/",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			fmt.Println(err)
			continue
		}
		switch err := p.CheckURL(u); {
		case err == nil:
			fmt.Println("allowed")
		case errors.Is(err, netpolicy.ErrScheme):
			fmt.Println("https required")
		case errors.Is(err, netpolicy.ErrBlockedAddress):
			fmt.Println("internal address")
		default:
			fmt.Println(err)
		}
	}
	// Output:
	// allowed
	// https required
	// internal address
	// netpolicy: invalid url: user information in url
}

// CheckAddr classifies one address. IPv4-mapped and NAT64 forms are judged
// by the IPv4 address they carry, so they cannot smuggle an internal
// address past the check. AllowPrivate relaxes the policy for development;
// unspecified and multicast addresses stay blocked.
func ExamplePolicy_CheckAddr() {
	strict := netpolicy.Policy{}
	dev := netpolicy.Policy{AllowPrivate: true}

	for _, s := range []string{"93.184.215.14", "10.0.0.7", "::ffff:127.0.0.1", "0.0.0.0"} {
		addr := netip.MustParseAddr(s)
		fmt.Printf("%-17s strict: %-5v dev: %v\n", s, strict.CheckAddr(addr) == nil, dev.CheckAddr(addr) == nil)
	}
	// Output:
	// 93.184.215.14     strict: true  dev: true
	// 10.0.0.7          strict: false dev: true
	// ::ffff:127.0.0.1  strict: false dev: true
	// 0.0.0.0           strict: false dev: false
}

// PrivatePrefixes opens chosen internal ranges. Unlike AllowPrefixes it
// never opens a cloud metadata or link-local address, however wide the
// entry is.
func ExamplePolicy_privatePrefixes() {
	scoped := netpolicy.Policy{PrivatePrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	wide := netpolicy.Policy{PrivatePrefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}}
	exception := netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}}

	for _, s := range []string{"10.0.5.20", "192.168.1.1", "169.254.169.254"} {
		addr := netip.MustParseAddr(s)
		fmt.Printf("%-15s scoped: %-5v wide: %-5v AllowPrefixes: %v\n", s,
			scoped.CheckAddr(addr) == nil, wide.CheckAddr(addr) == nil, exception.CheckAddr(addr) == nil)
	}
	// Output:
	// 10.0.5.20       scoped: true  wide: true  AllowPrefixes: true
	// 192.168.1.1     scoped: false wide: true  AllowPrefixes: true
	// 169.254.169.254 scoped: false wide: false AllowPrefixes: true
}

// The client from Policy.Client checks every address it connects to, after
// DNS resolution. Here the target is a test server on loopback: the zero
// policy refuses to connect, while an explicit exception for that one
// address lets the request through.
func ExamplePolicy_Client() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	}))
	defer srv.Close()

	get := func(p netpolicy.Policy) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
		if err != nil {
			fmt.Println(err)
			return
		}
		resp, err := p.Client(10 * time.Second).Do(req)
		if errors.Is(err, netpolicy.ErrBlockedAddress) {
			fmt.Println("blocked")
			return
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		fmt.Println(resp.Status)
	}

	get(netpolicy.Policy{})
	get(netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	// Output:
	// blocked
	// 200 OK
}

// Fetch checks the URL, sends a GET with a policy client, refuses
// redirects and reads at most maxBytes of the body. Create the client once
// and reuse it. This example allows plain http and private addresses only
// because its server is a local test server.
func ExamplePolicy_Fetch() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"issuer":"https://idp.example.com"}`)
	}))
	defer srv.Close()

	p := netpolicy.Policy{
		AllowPrivate: true,
		AllowHTTP:    func(host string) bool { return host == "127.0.0.1" },
	}
	client := p.Client(10 * time.Second)

	f, err := p.Fetch(context.Background(), client, srv.URL+"/.well-known/openid-configuration", 64<<10)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(f.StatusCode, f.Header.Get("Content-Type"))
	fmt.Println(string(f.Body))

	_, err = p.Fetch(context.Background(), client, srv.URL, 8)
	fmt.Println(errors.Is(err, netpolicy.ErrTooLarge))
	// Output:
	// 200 application/json
	// {"issuer":"https://idp.example.com"}
	// true
}

// SameSite checks that the endpoints a provider advertises live on the
// provider's own site. Without a public suffix list it accepts only the
// same host and its parent or subdomains; pass a list (for example
// golang.org/x/net/publicsuffix.List) to accept sibling hosts too.
func ExampleSameSite() {
	issuer, _ := url.Parse("https://example.com")
	for _, raw := range []string{
		"https://example.com/oauth/token",
		"https://keys.example.com/jwks.json",
		"https://example.net/jwks.json",
		"http://example.com/oauth/token",
	} {
		endpoint, _ := url.Parse(raw)
		fmt.Println(netpolicy.SameSite(issuer, endpoint, nil), raw)
	}
	// Output:
	// true https://example.com/oauth/token
	// true https://keys.example.com/jwks.json
	// false https://example.net/jwks.json
	// false http://example.com/oauth/token
}

// StreamingClient has no total timeout, so a long response (a stream of
// events, a large download) is not cut off. Address, redirect and proxy
// rules are the same as Client's.
func ExamplePolicy_StreamingClient() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "event 1\n")
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, "event 2\n")
	}))
	defer srv.Close()

	p := netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(string) bool { return true }}
	client := p.StreamingClient(10 * time.Second) // header timeout only

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	fmt.Print(string(body))
	// Output:
	// event 1
	// event 2
}

// Transport and DialControl let you build your own client or dialer and
// keep the policy's address check. Set CheckRedirect to refuse redirects.
func ExamplePolicy_Transport() {
	p := netpolicy.Policy{}
	client := &http.Client{
		Transport: p.Transport(10 * time.Second),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	fmt.Println(client.Timeout, client.Transport != nil, client.CheckRedirect != nil)

	// The dial control alone, for a net.Dialer of your own:
	err := p.DialControl()("tcp", "10.0.0.1:80", nil)
	fmt.Println(errors.Is(err, netpolicy.ErrBlockedAddress))
	// Output:
	// 0s true true
	// true
}

// TrustedEndpoint builds a policy for one operator-configured base URL,
// such as a local gateway: that host may be loopback and plain http, and
// nothing else changes.
func ExampleTrustedEndpoint() {
	p, base, err := netpolicy.TrustedEndpoint("http://127.0.0.1:9000/api")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(base.Host, p.CheckURL(base) == nil)
	fmt.Println(p.CheckAddr(netip.MustParseAddr("127.0.0.1")) == nil)
	fmt.Println(p.CheckAddr(netip.MustParseAddr("10.0.0.1")) == nil)
	// Output:
	// 127.0.0.1:9000 true
	// true
	// false
}
