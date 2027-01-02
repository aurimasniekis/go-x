//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// byConnection identifies every request as alice, as a listener that only one
// client reaches does.
func byConnection(e *env) gateway.Authenticator {
	return gateway.AuthenticatorFunc(func(context.Context, *http.Request) (gateway.Identity, error) {
		return e.identity["alice"], nil
	})
}

// With identity from the connection, a browser uses it for any page it shows.
func TestEndpointRefusesOtherSites(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		tls    bool
		header string // HOST stands for the request's own
		ok     bool
	}{
		{"neither header", true, "", true},
		{"same origin", true, "Sec-Fetch-Site: same-origin\r\nOrigin: https://HOST\r\n", true},
		{"typed by the user", true, "Sec-Fetch-Site: none\r\n", true},
		{"cross site", true, "Sec-Fetch-Site: cross-site\r\n", false},
		{"same site", true, "Sec-Fetch-Site: same-site\r\n", false},
		{"cross site next to same origin", true, "Sec-Fetch-Site: same-origin\r\nSec-Fetch-Site: cross-site\r\n", false},
		{"other origin", true, "Origin: https://evil.example\r\n", false},
		{"opaque origin", true, "Origin: null\r\n", false},
		{"other port", true, "Origin: https://HOST:444\r\n", false},
		{"plain origin on TLS", true, "Origin: http://HOST\r\n", false},
		{"not a URL", true, "Origin: HOST\r\n", false},
		{"one of two origins", true, "Origin: https://HOST\r\nOrigin: https://evil.example\r\n", false},
		{"plaintext", false, "Origin: http://HOST\r\n", true},
		// Something in front of the gateway may have ended TLS.
		{"https origin without TLS", false, "Origin: https://HOST\r\n", true},
		{"plaintext, other origin", false, "Origin: http://evil.example\r\n", false},
	}
	for _, c := range cases {
		for _, method := range []string{"GET", "POST"} {
			t.Run(c.name+" "+method, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				s := serveEndpoints(t, e, c.tls, gateway.EndpointConfig{
					Endpoints:     []gateway.Endpoint{e.endpoint("api", "")},
					Authenticator: byConnection(e),
					Hosts:         []string{"127.0.0.1"},
				})
				req, err := http.NewRequestWithContext(t.Context(), method, s.server.URL+"/api/x", nil)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.SplitSeq(strings.ReplaceAll(c.header, "HOST", req.URL.Host), "\r\n") {
					if name, value, found := strings.Cut(line, ": "); found {
						req.Header.Add(name, value)
					}
				}
				resp, body := roundTrip(t, s.client(t), req)
				switch {
				case c.ok:
					if resp.StatusCode != http.StatusOK || e.up.count() != 1 {
						t.Errorf("%d %s", resp.StatusCode, body)
					}
				case resp.StatusCode != http.StatusForbidden || refusalCode(body) != "cross_origin" ||
					e.up.count() != 0 || len(e.decider.Calls()) != 0:
					t.Errorf("%d %s, %d upstream", resp.StatusCode, body, e.up.count())
				}
			})
		}
	}
}

// An Authenticator that falls back to the connection serves a request without
// the identity header, which a web page can make a browser send.
func TestEndpointWithAFallbackRefusesOtherSites(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := serveEndpoints(t, e, true, gateway.EndpointConfig{
				Endpoints:       []gateway.Endpoint{e.endpoint("api", "")},
				Authenticator:   byConnection(e),
				IdentityHeaders: []string{"Authorization"},
			})
			req, err := http.NewRequestWithContext(t.Context(), method, s.server.URL+"/api/x", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Origin", "https://evil.example")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			resp, body := roundTrip(t, s.client(t), req)
			wantRefusal(t, resp, body, http.StatusForbidden, "cross_origin")
			if e.up.count() != 0 || len(e.decider.Calls()) != 0 {
				t.Errorf("%d upstream", e.up.count())
			}
		})
	}
}

// A header that only the program can send identifies it on every request.
func TestEndpointWithAnIdentityHeaderTakesAnyOrigin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	resp, _ := api(t, e).get(t, "/api/x", "Origin", "https://app.example", "Sec-Fetch-Site", "cross-site")
	if resp.StatusCode != http.StatusOK || e.up.count() != 1 {
		t.Errorf("%d", resp.StatusCode)
	}
}

func TestEndpointHosts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		host string
		ok   bool
	}{
		{"gateway", true},
		{"GATEWAY.:1234", true},
		{"[fd00::1]:8080", true},
		{"[FD00:0::1]", true},
		// A name of a page's own that resolves to the gateway.
		{"evil.example", false},
		{"gateway.evil.example", false},
		{"fd00::1", false},
		{"", false},
	}
	for _, c := range cases {
		for _, identity := range []bool{false, true} {
			t.Run(c.host, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				config := gateway.EndpointConfig{
					Endpoints:     []gateway.Endpoint{e.endpoint("api", "")},
					Authenticator: byConnection(e),
					Hosts:         []string{"Gateway.", "[fd00::1]"},
				}
				if identity {
					config.Authenticator, config.IdentityHeaders = bearer(e), []string{"Authorization"}
				}
				s := serveEndpoints(t, e, false, config)
				resp, body, _ := raw(t, s.server.Listener.Addr().String(), "GET /api/x HTTP/1.1\r\nHost: "+c.host+
					"\r\nOrigin: http://"+c.host+"\r\nAuthorization: Bearer alice\r\n\r\n")
				switch {
				case c.ok:
					if resp.StatusCode != http.StatusOK || e.up.count() != 1 {
						t.Errorf("%d %s", resp.StatusCode, body)
					}
				// net/http refuses some of these itself.
				case resp.StatusCode == http.StatusOK || e.up.count() != 0:
					t.Errorf("%d %s", resp.StatusCode, body)
				case resp.StatusCode != http.StatusBadRequest && refusalCode(body) != "unknown_host":
					t.Errorf("%d %s", resp.StatusCode, body)
				}
			})
		}
	}
}

func TestEndpointHostsAreChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	plain := []gateway.Endpoint{e.endpoint("api", "")}
	for _, host := range []string{"", "a b", "a:1", "a:80", "::1", "[::1]:80", "[::1", "a/b", "http://a"} {
		_, err := e.gateway.NewEndpointHandler(gateway.EndpointConfig{Hosts: []string{host}})
		if !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%q: %v", host, err)
		}
	}
	if _, err := e.gateway.NewEndpointHandler(gateway.EndpointConfig{Endpoints: plain}); !errors.Is(err, gateway.ErrInvalidOption) {
		t.Errorf("plaintext by connection: %v", err)
	}
	h, err := e.gateway.NewEndpointHandler(gateway.EndpointConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.SetEndpoints(plain); !errors.Is(err, gateway.ErrInvalidOption) {
		t.Errorf("SetEndpoints: %v", err)
	}
	if _, err := new(gateway.Gateway).NewEndpointHandler(gateway.EndpointConfig{}); !errors.Is(err, gateway.ErrInvalidOption) {
		t.Errorf("the zero Gateway: %v", err)
	}
}

// A redirect that names the gateway would keep the client on it, with its
// identity, on another endpoint.
func TestEndpointDropsALocationThatNamesTheGateway(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, host, to, want string }{
		{"own host", "gateway:8080", "http://gateway:8080/b/x", ""},
		{"own host, other scheme", "gateway:8080", "https://GATEWAY.:8080/b/x", ""},
		{"own host, scheme relative", "gateway:8080", "//gateway:8080/b/x", ""},
		{"own host with a user", "gateway:8080", "https://u@gateway:8080/b/x", ""},
		{"own host, other port", "gateway:8080", "https://gateway/b/x", "https://gateway/b/x"},
		{"no port, https", "gateway", "https://gateway/b/x", ""},
		{"no port, explicit 443", "gateway", "https://gateway:443/b/x", ""},
		{"no port, http", "gateway", "http://gateway:80/b/x", ""},
		// Without a scheme it gets the upstream's, which is https here.
		{"scheme relative, Host with the https port", "gateway:443", "//gateway/b/x", ""},
		{"no port, another", "gateway", "https://gateway:8443/b/x", "https://gateway:8443/b/x"},
		{"a configured name", "gateway", "https://alias.example:9/b/x", ""},
		{"a port written otherwise", "gateway", "https://gateway:0443/b/x", ""},
		{"an empty port", "gateway", "https://gateway:/b/x", ""},
		{"a host written otherwise", "gateway", "https://ｇateway/b/x", ""},
		{"another host", "gateway", "https://other.example/b/x", "https://other.example/b/x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", c.to)
				w.Header().Set("Content-Location", c.to)
				w.WriteHeader(http.StatusTemporaryRedirect)
			}
			config := gateway.EndpointConfig{
				Endpoints:       []gateway.Endpoint{e.endpoint("a", "")},
				Authenticator:   bearer(e),
				IdentityHeaders: []string{"Authorization"},
			}
			if c.name == "a configured name" {
				config.Hosts = []string{"gateway", "alias.example"}
			}
			s := serveEndpoints(t, e, false, config)
			resp, _, _ := raw(t, s.server.Listener.Addr().String(), "GET /a/x HTTP/1.1\r\nHost: "+c.host+"\r\nAuthorization: Bearer alice\r\n\r\n")
			for _, name := range []string{"Location", "Content-Location"} {
				if got := resp.Header.Get(name); got != c.want {
					t.Errorf("%s: %q became %q, want %q", name, c.to, got, c.want)
				}
			}
		})
	}
}

// A client that follows redirects does not reach another endpoint by one.
func TestARedirectDoesNotReachAnotherEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var gatewayURL string
	e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", gatewayURL+"/b/delete?all=1")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("a", "/a"), e.endpoint("b", "/b")},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	gatewayURL = s.server.URL
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.server.URL+"/a/x", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer alice")
	c := s.client(t)
	c.CheckRedirect = nil
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || e.up.count() != 1 {
		t.Errorf("%d, %d requests upstream", resp.StatusCode, e.up.count())
	}
}

// Headers that make a server run another method, path or host do not go
// upstream.
func TestOverrideHeadersAreRemoved(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	names := []string{"X-Original-Uri", "X-Original-Method", "X-Original-Host", "X-Http-Path-Override"}
	var header []string
	for _, n := range names {
		header = append(header, n, "/admin")
	}
	api(t, e).get(t, "/api/x", header...)
	got, _ := e.up.last(t)
	for _, n := range names {
		if got.Header.Get(n) != "" {
			t.Errorf("%s reached the upstream", n)
		}
	}
}
