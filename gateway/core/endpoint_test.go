//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestEndpointForwardsWithoutTheIdentity(t *testing.T) {
	t.Parallel()
	var attached, seen string
	var mu sync.Mutex
	e := newEnv(t, gateway.WithCredentials(attaching(func(_ context.Context, tenant, ref string, out *http.Request) (func(int), error) {
		mu.Lock()
		defer mu.Unlock()
		attached = tenant + " " + ref + " " + out.URL.Scheme + " " + out.Host
		out.Header.Set("X-Secret", "s3cret")
		return func(int) {}, nil
	})))
	verdict := gateway.Verdict{Allow: true, Credential: "api/key", KeepClientCredentials: false}
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		return verdict, nil
	})
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints: []gateway.Endpoint{e.endpoint("api", "/base")},
		Authenticator: gateway.AuthenticatorFunc(func(ctx context.Context, r *http.Request) (gateway.Identity, error) {
			mu.Lock()
			seen = r.URL.String() + " " + r.Header.Get("X-Other") + r.Header.Get("Cookie")
			mu.Unlock()
			return bearer(e).Authenticate(ctx, r)
		}),
		IdentityHeaders: []string{"Authorization", "X-Token"},
	})
	resp, body := s.get(t, "/api/v1/%7ex?q=1&token=t", "X-Other", "kept", "X_TOKEN", "abc", "Cookie", "a=b")
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("status %d %q", resp.StatusCode, body)
	}
	got, _ := e.up.last(t)
	if got.URL.Path != "/base/v1/~x" || got.URL.RawQuery != "q=1&token=t" || got.Host != e.server.TLSAddr() {
		t.Errorf("upstream got %s %s", got.Host, got.URL)
	}
	for name := range got.Header {
		if k := strings.ReplaceAll(strings.ToLower(name), "_", "-"); k == "authorization" || k == "x-token" || k == "cookie" {
			t.Errorf("header %s reached the upstream", name)
		}
	}
	if got.Header.Get("X-Other") != "kept" || got.Header.Get("X-Secret") != "s3cret" {
		t.Errorf("headers %v", got.Header)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen != "/api/v1/~x " && seen != "/api/v1/%7ex " {
		t.Errorf("authenticator saw %q", seen)
	}
	if want := "blue api/key https " + e.server.TLSAddr(); attached != want {
		t.Errorf("attached %q, want %q", attached, want)
	}
	op := e.decider.Calls()[0].Operation
	if op.Entry != gateway.EntryEndpoint || op.Endpoint != "api" || op.Scheme != "https" || op.Path != "/base/v1/~x" ||
		op.Protocol != gateway.ProtocolHTTP || !op.Inspected || op.WillInspect || op.Identity.ID != "alice" {
		t.Errorf("operation %+v", op)
	}
	if s := e.ended(gateway.ProtocolHTTP); s.Operation.Endpoint != "api" || s.Status != http.StatusOK {
		t.Errorf("summary %+v", s)
	}
	events := e.audit.Events()
	if len(events) != 2 || events[0].Details["entry"] != "endpoint" || events[0].Details["endpoint"] != "api" {
		t.Errorf("events %+v", events)
	}
}

// The identity header is removed also when the Verdict keeps the client's
// credentials.
func TestEndpointIdentityIsNeverForwarded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.decider.Set(allow(gateway.Verdict{Allow: true, KeepClientCredentials: true}))
	s := api(t, e)
	resp, _ := s.get(t, "/api/x", "X-Api-Key", "the clients own", "Cookie", "a=b")
	got, _ := e.up.last(t)
	if resp.StatusCode != http.StatusOK || got.Header.Get("Authorization") != "" || got.Header.Get("X-Api-Key") != "the clients own" {
		t.Errorf("status %d, headers %v", resp.StatusCode, got.Header)
	}
	if got.Header.Get("Cookie") != "" {
		t.Error("a cookie of the gateway's origin reached the upstream")
	}
}

func allow(v gateway.Verdict) gateway.DeciderFunc {
	return func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return v, nil }
}

func TestEndpointRefusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tlsOnly := e.endpoint("secure", "")
	tlsOnly.Plaintext = false
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("api", "/base"), tlsOnly},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	const alice = "Authorization: Bearer alice\r\n"
	cases := []struct {
		name, line, header string
		status             int
		code               string
	}{
		{"unauthenticated", "GET /api/x", "", 401, "unauthenticated"},
		{"unknown to the unauthenticated", "GET /nope", "", 401, "unauthenticated"},
		{"unknown endpoint", "GET /nope/x", alice, 404, "unknown_endpoint"},
		{"encoded name", "GET /%61pi/x", alice, 404, "unknown_endpoint"},
		{"root", "GET /", alice, 404, "unknown_endpoint"},
		{"no TLS", "GET /secure/x", alice, 403, "tls_required"},
		{"CONNECT", "CONNECT example.com:443", alice, 400, "bad_request"},
		{"proxy request", "GET http://example.com/api/x", alice, 400, "bad_request"},
		{"dot segment", "GET /api/../x", alice, 400, "invalid_path"},
		{"encoded dots", "GET /api/%2e%2e/x", alice, 400, "invalid_path"},
		{"encoded slash", "GET /api/..%2fx", alice, 400, "invalid_path"},
		{"encoded backslash", "GET /api/..%5cx", alice, 400, "invalid_path"},
		{"dots with a parameter", "GET /api/..;/x", alice, 400, "invalid_path"},
		{"empty segment", "GET /api//x", alice, 400, "invalid_path"},
		{"TRACE", "TRACE /api/x", alice, 403, "method_refused"},
		{"other upgrade", "GET /api/x", alice + "Connection: upgrade\r\nUpgrade: other\r\n", 501, "upgrade_unsupported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resp, body, _ := raw(t, s.server.Listener.Addr().String(), c.line+" HTTP/1.1\r\nHost: gateway\r\n"+c.header+"\r\n")
			if resp.StatusCode != c.status || !strings.Contains(body, `"`+c.code+`"`) {
				t.Errorf("status %d %s, want %d %s", resp.StatusCode, body, c.status, c.code)
			}
		})
	}
	t.Cleanup(func() {
		if n := e.up.count(); n != 0 {
			t.Errorf("%d requests reached the upstream", n)
		}
	})
}

func TestEndpointsAreRefusedByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, config := range map[string]gateway.EndpointConfig{
		"zero":             {},
		"no authenticator": {Endpoints: []gateway.Endpoint{e.endpoint("api", "")}},
	} {
		s := serveEndpoints(t, e, false, config)
		if resp, _ := s.get(t, "/api/x"); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d", name, resp.StatusCode)
		}
	}
	zero := &gateway.EndpointHandler{}
	if err := zero.SetEndpoints(nil); !errors.Is(err, gateway.ErrInvalidOption) {
		t.Errorf("SetEndpoints: %v", err)
	}
	// The proxy handler does not serve endpoints.
	resp, _, _ := raw(t, e.proxy.Addr(), "GET /api/x HTTP/1.1\r\nHost: gateway\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n")
	if resp.StatusCode != http.StatusBadRequest || e.up.count() != 0 {
		t.Errorf("proxy: status %d", resp.StatusCode)
	}
}

func TestInvalidEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ok := "https://api.example.com"
	for name, endpoint := range map[string]gateway.Endpoint{
		"no name":            {Upstream: ok},
		"slash in name":      {Name: "a/b", Upstream: ok},
		"dot name":           {Name: "..", Upstream: ok},
		"encoded name":       {Name: "a%62", Upstream: ok},
		"no scheme":          {Name: "a", Upstream: "api.example.com"},
		"other scheme":       {Name: "a", Upstream: "ftp://api.example.com"},
		"user":               {Name: "a", Upstream: "https://u:p@api.example.com"}, //nolint:gosec // refused, not used
		"query":              {Name: "a", Upstream: "https://api.example.com/v1?x=1"},
		"query without path": {Name: "a", Upstream: "https://api.example.com?x=1"},
		"fragment":           {Name: "a", Upstream: "https://api.example.com/v1#f"},
		"dot segment":        {Name: "a", Upstream: "https://api.example.com/v1/.."},
		"encoded dots":       {Name: "a", Upstream: "https://api.example.com/%2e%2e"},
		"encoded slash":      {Name: "a", Upstream: "https://api.example.com/a%2fb"},
		"not normal":         {Name: "a", Upstream: "https://api.example.com/%7e"},
		"bad host":           {Name: "a", Upstream: "https://exa mple.com"},
	} {
		_, err := e.gateway.NewEndpointHandler(gateway.EndpointConfig{Endpoints: []gateway.Endpoint{endpoint}})
		if !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, config := range map[string]gateway.EndpointConfig{
		"twice":  {Endpoints: []gateway.Endpoint{{Name: "a", Upstream: ok}, {Name: "a", Upstream: ok}}},
		"header": {IdentityHeaders: []string{"a b"}},
	} {
		if _, err := e.gateway.NewEndpointHandler(config); !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An endpoint is no way around the address checks.
func TestEndpointDialIsChecked(t *testing.T) {
	t.Parallel()
	t.Run("private address", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithNetPolicy(netpolicy.Policy{}))
		resp, body := api(t, e).get(t, "/api/x")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "address_blocked") || e.up.count() != 0 {
			t.Errorf("status %d %s, %d requests", resp.StatusCode, body, e.up.count())
		}
	})
	t.Run("the gateway itself", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := api(t, e)
		host, _, _ := strings.Cut(e.server.TLSAddr(), ":")
		self := gateway.Endpoint{Name: "self", Upstream: "http://" + host + ":" + portText(portOf(t, s.server.Listener.Addr().String())), Plaintext: true}
		if err := s.handler.SetEndpoints([]gateway.Endpoint{self}); err != nil {
			t.Fatal(err)
		}
		resp, body := s.get(t, "/self/x")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "address_blocked") {
			t.Errorf("status %d %s", resp.StatusCode, body)
		}
	})
}

func TestEndpointOverTLSAndPlainUpstream(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := serveEndpoints(t, e, true, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{{Name: "plain", Upstream: "http://" + e.server.Addr() + "/"}},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	resp, _ := s.get(t, "/plain")
	got, _ := e.up.last(t)
	if resp.StatusCode != http.StatusOK || got.URL.Path != "/" || e.decider.Calls()[0].Operation.Scheme != "http" {
		t.Errorf("status %d, path %q", resp.StatusCode, got.URL.Path)
	}
}

// With identity from the connection nothing checks the Host: the guide states
// that.
func TestEndpointDoesNotCheckTheHost(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints: []gateway.Endpoint{e.endpoint("api", "")},
		Authenticator: gateway.AuthenticatorFunc(func(context.Context, *http.Request) (gateway.Identity, error) {
			return gateway.Identity{ID: "conn"}, nil
		}),
	})
	resp, _, _ := raw(t, s.server.Listener.Addr().String(), "GET /api/x HTTP/1.1\r\nHost: other.example\r\nOrigin: https://page.example\r\n\r\n")
	if resp.StatusCode != http.StatusOK || e.up.count() != 1 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestEndpointRewritesLocation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithCredentials(attaching(func(_ context.Context, _, _ string, out *http.Request) (func(int), error) {
		out.URL.RawQuery += "&key=s3cret"
		return func(int) {}, nil
	})))
	e.decider.Set(allow(gateway.Verdict{Allow: true, Credential: "c"}))
	e.up.respond = func(w http.ResponseWriter, r *http.Request) {
		to := r.Header.Get("X-To")
		w.Header().Set("Location", to)
		w.Header().Set("Content-Location", to)
		w.WriteHeader(http.StatusFound)
	}
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("api", "/base")},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	origin := "https://" + e.server.TLSAddr()
	_, port, _ := strings.Cut(e.server.TLSAddr(), ":")
	host, _, _ := strings.Cut(e.server.TLSAddr(), ":")
	cases := []struct{ name, from, want string }{
		{"absolute", origin + "/base/next?a=1#f", "/api/next?a=1#f"},
		{"upper case host", "https://" + strings.ToUpper(host) + ".:" + port + "/base/x", "/api/x"},
		{"user in it", "https://u:p@" + e.server.TLSAddr() + "/base/x", "/api/x"},
		{"the base itself", origin + "/base", "/api"},
		{"scheme relative", "//" + e.server.TLSAddr() + "/base/x", "/api/x"},
		{"path", "/base/x", "/api/x"},
		{"relative", "next", "/api/dir/next"},
		{"parent", "../up", "/api/up"},
		{"query only", "?page=2", "/api/dir/item?page=2"},
		{"fragment only", "#top", "/api/dir/item?q=1#top"},
		{"outside the base", "/login", origin + "/login"},
		{"beside the base", "/basement", origin + "/basement"},
		{"climbing out", "../../../other", origin + "/other"},
		{"outside, absolute", origin + "/login", origin + "/login"},
		{"encoded dots", "/base/%2e%2e/%2e%2e/other", origin + "/base/%2e%2e/%2e%2e/other"},
		{"encoded slash", "/base/..%2fother", origin + "/base/..%2fother"},
		{"backslashes", `/\other.example`, origin + "/%5Cother.example"},
		{"other host", "https://other.example/base/x", "https://other.example/base/x"},
		{"other scheme", "http://" + e.server.TLSAddr() + "/base/x", "http://" + e.server.TLSAddr() + "/base/x"},
		{"other port", "https://" + host + "/base/x", "https://" + host + "/base/x"},
		{"other host, scheme relative", "//other.example/x", "https://other.example/x"},
		{"not a URL", "http://[::1", ""},
		{"no host", "https:/other", ""},
		{"no slashes", "http:../../other", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resp, _ := s.get(t, "/api/dir/item?q=1", "X-To", c.from)
			for _, name := range []string{"Location", "Content-Location"} {
				if got := resp.Header.Get(name); got != c.want {
					t.Errorf("%s: %q became %q, want %q", name, c.from, got, c.want)
				}
			}
		})
	}
	t.Cleanup(func() {
		if n := e.up.count(); n != len(cases) {
			t.Errorf("%d requests reached the upstream: a redirect was followed", n)
		}
	})
}

func TestEndpointCookiesAndOriginWideHeaders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.decider.Set(allow(gateway.Verdict{Allow: true, KeepClientCredentials: true}))
	e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		for _, c := range []string{
			"a=1", "b=2; Path=/; HttpOnly", "c=3; Path=/base/sub", "d=4; Path=/elsewhere", "e=5; Domain=other.example",
			"f=6; Domain=" + gatewayHost(e) + "; Path=/base", "not a cookie",
		} {
			h.Add("Set-Cookie", c)
		}
		for _, name := range []string{"Clear-Site-Data", "Refresh", "Service-Worker-Allowed", "Strict-Transport-Security", "Set-Cookie2"} {
			h.Set(name, "x")
		}
		h.Set("Link", "</base/next>; rel=next")
		h.Set("Trailer", "Set-Cookie, X-Sum")
		_, _ = io.WriteString(w, "ok")
		_ = http.NewResponseController(w).Flush()
		h.Set("Set-Cookie", "t=1")
		h.Set("X-Sum", "2")
	}
	with := e.endpoint("with", "/base")
	with.Cookies = true
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("without", "/base"), with},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	for _, name := range []string{"without", "with"} {
		resp, _ := s.get(t, "/"+name+"/dir/item", "Cookie", "sent=1")
		got, _ := e.up.last(t)
		cookies := resp.Header.Values("Set-Cookie")
		var want []string
		sent := ""
		if name == "with" {
			want = []string{"a=1; Path=/with/dir", "b=2; Path=/with; HttpOnly", "c=3; Path=/with/sub", "f=6; Path=/with"}
			sent = "sent=1"
		}
		if !slices.Equal(cookies, want) {
			t.Errorf("%s: cookies %q", name, cookies)
		}
		if got.Header.Get("Cookie") != sent {
			t.Errorf("%s: upstream got cookie %q", name, got.Header.Get("Cookie"))
		}
		for _, h := range []string{"Clear-Site-Data", "Refresh", "Service-Worker-Allowed", "Strict-Transport-Security", "Set-Cookie2"} {
			if resp.Header.Get(h) != "" {
				t.Errorf("%s: %s passed", name, h)
			}
		}
		if resp.Header.Get("Link") != "</base/next>; rel=next" {
			t.Errorf("%s: Link %q", name, resp.Header.Get("Link"))
		}
		if resp.Trailer.Get("Set-Cookie") != "" || resp.Trailer.Get("X-Sum") != "2" {
			t.Errorf("%s: trailers %v", name, resp.Trailer)
		}
	}
}

func gatewayHost(e *env) string {
	host, _, _ := strings.Cut(e.server.TLSAddr(), ":")
	return host
}

func TestSetEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("gone", ""), e.endpoint("changed", ""), e.endpoint("same", "")},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	open := func(name string) io.Reader {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.server.URL+"/"+name+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer alice")
		resp, err := s.client(t).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		first := make([]byte, len("first\n"))
		if _, err := io.ReadFull(resp.Body, first); err != nil {
			t.Fatal(err)
		}
		return resp.Body
	}
	gone, changed, same := open("gone"), open("changed"), open("same")

	// A table with a bad entry changes and cuts nothing.
	bad := []gateway.Endpoint{e.endpoint("new", ""), {Name: "x", Upstream: "nope"}}
	if err := s.handler.SetEndpoints(bad); !errors.Is(err, gateway.ErrInvalidOption) {
		t.Fatalf("SetEndpoints: %v", err)
	}
	if resp, _ := s.get(t, "/new/x"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("new after a refused table: %d", resp.StatusCode)
	}
	if resp, _ := s.get(t, "/gone/x"); resp.StatusCode != http.StatusOK || e.gateway.Stats().Flows < 3 {
		t.Errorf("gone after a refused table: %d", resp.StatusCode)
	}

	before := e.up.count()
	if err := s.handler.SetEndpoints([]gateway.Endpoint{e.endpoint("changed", "/v2"), e.endpoint("same", "")}); err != nil {
		t.Fatal(err)
	}
	brokenOff(t, gone)
	brokenOff(t, changed)
	close(e.up.release) // the cut streams may not have left the upstream yet
	if rest, err := io.ReadAll(same); err != nil || string(rest) != "last\n" {
		t.Errorf("the unchanged endpoint: %q, %v", rest, err)
	}
	if resp, _ := s.get(t, "/gone/x"); resp.StatusCode != http.StatusNotFound || e.up.count() != before {
		t.Errorf("removed endpoint: %d", resp.StatusCode)
	}
	s.get(t, "/changed/x")
	if got, _ := e.up.last(t); got.URL.Path != "/v2/x" {
		t.Errorf("changed endpoint went to %s", got.URL.Path)
	}
}

func TestEndpointFlowsAreRevoked(t *testing.T) {
	t.Parallel()
	cases := map[string]func(e *env){
		"invalidate": func(e *env) {
			e.decider.Set(allow(gateway.Verdict{}))
			e.gateway.Invalidate()
		},
		"disconnect": func(e *env) { e.gateway.Disconnect("alice") },
		"cut where": func(e *env) {
			e.gateway.CutWhere(func(f gateway.Flow) bool { return f.Operation.Endpoint == "api" })
		},
	}
	for name, revoke := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := api(t, e)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.server.URL+"/api/stream", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer alice")
			resp, err := s.client(t).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			first := make([]byte, len("first\n"))
			if _, err := io.ReadFull(resp.Body, first); err != nil {
				t.Fatal(err)
			}
			revoke(e)
			brokenOff(t, resp.Body)
			if e.up.count() != 1 {
				t.Errorf("%d requests", e.up.count())
			}
		})
	}
}

// A WebSocket through an endpoint needs Upgrade, like any other.
func TestEndpointWebSocket(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = switching("websocket")
	s := serveEndpoints(t, e, true, gateway.EndpointConfig{
		Endpoints:       []gateway.Endpoint{e.endpoint("api", "")},
		Authenticator:   bearer(e),
		IdentityHeaders: []string{"Authorization"},
	})
	request := "GET /api/ws HTTP/1.1\r\nHost: gateway\r\nAuthorization: Bearer alice\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
	open := func() (*http.Response, *tls.Conn) {
		dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // a test server
		c, err := dialer.DialContext(t.Context(), "tcp", s.server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conn, ok := c.(*tls.Conn)
		if !ok {
			t.Fatal("not a TLS connection")
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(conn, request); err != nil {
			t.Fatal(err)
		}
		return readResponse(t, conn), conn
	}
	resp, conn := open()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", resp.StatusCode)
	}
	echo := make([]byte, len("hello\nping"))
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, echo); err != nil || string(echo) != "hello\nping" {
		t.Fatalf("echo %q: %v", echo, err)
	}
	e.decider.Set(allow(gateway.Verdict{Allow: true}))
	e.gateway.Invalidate()
	brokenOff(t, conn)
	if resp, _ := open(); resp.StatusCode != http.StatusNotImplemented || e.up.count() != 1 {
		t.Errorf("without Upgrade: %d, %d requests", resp.StatusCode, e.up.count())
	}
}
