package gateway_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// bearer identifies "Authorization: Bearer <user>".
func bearer(e *env) gateway.Authenticator {
	return gateway.AuthenticatorFunc(func(_ context.Context, r *http.Request) (gateway.Identity, error) {
		user, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		id, known := e.identity[user]
		if !found || !known {
			return gateway.Identity{}, errors.New("unknown")
		}
		return id, nil
	})
}

// attaching is Credentials as a function.
type attaching func(ctx context.Context, tenant, ref string, out *http.Request) (func(int), error)

func (f attaching) Attach(ctx context.Context, tenant, ref string, out *http.Request) (func(int), error) {
	return f(ctx, tenant, ref, out)
}

// endpoints is a served endpoint handler.
type endpoints struct {
	handler *gateway.EndpointHandler
	server  *httptest.Server
}

// serveEndpoints serves the table over plain HTTP, or over TLS.
func serveEndpoints(t *testing.T, e *env, useTLS bool, config gateway.EndpointConfig) *endpoints {
	t.Helper()
	h, err := e.gateway.NewEndpointHandler(config)
	if err != nil {
		t.Fatalf("NewEndpointHandler: %v", err)
	}
	s := httptest.NewUnstartedServer(h)
	if useTLS {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // cut what a test left open
		_ = e.gateway.Shutdown(ctx)
		s.Close()
	})
	return &endpoints{handler: h, server: s}
}

// api is the plaintext endpoint "api" of the upstream, with a bearer identity.
func api(t *testing.T, e *env) *endpoints {
	t.Helper()
	return serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("api", "")},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
}

// endpoint maps name to the TLS upstream, below base, for plaintext clients.
func (e *env) endpoint(name, base string) gateway.Endpoint {
	return gateway.Endpoint{Name: name, Upstream: "https://" + e.server.TLSAddr() + base, Plaintext: true}
}

func (s *endpoints) client(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // a test server
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// get asks for the path as alice, with further headers as name and value.
func (s *endpoints) get(t *testing.T, path string, header ...string) (*http.Response, string) {
	t.Helper()
	return s.do(t, http.MethodGet, path, header...)
}

func (s *endpoints) do(t *testing.T, method, path string, header ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer alice")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header[header[i]] = append(req.Header[header[i]], header[i+1])
	}
	return roundTrip(t, s.client(t), req)
}

func roundTrip(t *testing.T, c *http.Client, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, string(body)
}

// raw writes a request as it is and returns the response and the connection.
func raw(t *testing.T, address, request string) (*http.Response, string, net.Conn) {
	t.Helper()
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	resp, body := send(t, conn, request)
	return resp, body, conn
}
