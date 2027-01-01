//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestRefusedWithoutAuthorityToAllow(t *testing.T) {
	t.Parallel()
	failing := gatewaytest.NewDecider(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: true}, errors.New("policy is stale")
	})
	panicking := gatewaytest.NewDecider(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		panic("boom")
	})
	expired := gatewaytest.Authenticator{"alice": {ID: "alice", ExpiresAt: time.Now().Add(-time.Second)}}
	tests := []struct {
		name   string
		opts   []gateway.Option
		user   string
		status int
		code   string
	}{
		{"no authenticator", []gateway.Option{gateway.WithAuthenticator(nil)}, "alice", 407, "unauthenticated"},
		{"unknown client", nil, "mallory", 407, "unauthenticated"},
		{"no credentials", nil, "", 407, "unauthenticated"},
		{"identity without ID", []gateway.Option{gateway.WithAuthenticator(gatewaytest.Authenticator{"alice": {}})}, "alice", 407, "unauthenticated"},
		{"expired identity", []gateway.Option{gateway.WithAuthenticator(expired)}, "alice", 407, "unauthenticated"},
		{"no decider", []gateway.Option{gateway.WithDecider(nil)}, "alice", 403, "denied"},
		{"zero verdict", []gateway.Option{gateway.WithDecider(&gatewaytest.Decider{})}, "alice", 403, "denied"},
		{"decider error", []gateway.Option{gateway.WithDecider(failing)}, "alice", 503, "decision_unavailable"},
		{"decider panic", []gateway.Option{gateway.WithDecider(panicking)}, "alice", 503, "decision_unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tt.opts...)
			c := e.client(tt.user)

			resp, body := get(t, c, e.server.PlainURL("/x"))
			wantRefusal(t, resp, body, tt.status, tt.code)
			if tt.status == 407 && resp.Header.Get("Proxy-Authenticate") == "" {
				t.Error("no challenge")
			}

			// The same through CONNECT, as a tunnel would be.
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.URL("/x"), nil)
			if err != nil {
				t.Fatal(err)
			}
			if inner, err := c.Do(req); err == nil {
				b, _ := io.ReadAll(inner.Body)
				_ = inner.Body.Close()
				wantRefusal(t, inner, string(b), tt.status, tt.code)
			}
			if n := e.up.count(); n != 0 {
				t.Errorf("%d requests reached the upstream", n)
			}
		})
	}
}

func TestZeroGateway(t *testing.T) {
	t.Parallel()
	var g gateway.Gateway
	for _, method := range []string{http.MethodGet, http.MethodConnect} {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, "http://example.com/", nil))
		if w.Code != http.StatusProxyAuthRequired {
			t.Errorf("%s: status %d", method, w.Code)
		}
	}
	g.Invalidate()
	g.Disconnect("x")
	if err := g.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]gateway.Option{
		"nil":            nil,
		"flows":          gateway.WithMaxFlows(0),
		"total flows":    gateway.WithMaxTotalFlows(-1),
		"body":           gateway.WithMaxBody(0),
		"buffered":       gateway.WithMaxBufferedBody(0),
		"revalidate":     gateway.WithRevalidate(time.Millisecond),
		"decide":         gateway.WithDecideTimeout(0),
		"idle":           gateway.WithIdleTimeout(0),
		"header timeout": gateway.WithResponseHeaderTimeout(0),
		"header name":    gateway.WithCredentialHeaders(" "),
		"mode":           gateway.WithTLSMode(gateway.TLSDisabled + 1),
	} {
		if _, err := gateway.New(o); !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestForwardsWhatWasDecided(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"plain", "inspected"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithCredentialHeaders("X-Team-Token"))
			url := e.server.PlainURL("/%61pi/a%3ab|c?q=%2F..")
			scheme := "http"
			if kind == "inspected" {
				url, scheme = e.server.URL("/%61pi/a%3ab|c?q=%2F.."), "https"
			}
			header := http.Header{}
			for _, h := range []string{
				"Authorization", "Cookie", "X-Api-Key", "X-Team-Token", "X_Api_Key",
				"X-Http-Method-Override", "X-Original-Url", "X-Forwarded-Host", "Forwarded", "X-Keep",
			} {
				header.Set(h, "v")
			}
			resp, body := do(t, e.client("alice"), http.MethodPost, url, strings.NewReader("hello"), header)
			if resp.StatusCode != http.StatusOK || body != "ok" {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}
			if kind == "inspected" && resp.ProtoMajor != 2 {
				t.Errorf("client protocol %s", resp.Proto)
			}

			calls := e.decider.Calls()
			if kind == "inspected" {
				calls = calls[1:] // the connection's own
			}
			if len(calls) != 1 || !calls[0].First {
				t.Fatalf("calls: %+v", calls)
			}
			op := calls[0].Operation
			if op.Protocol != gateway.ProtocolHTTP || op.Scheme != scheme || op.Host != gatewaytest.Host ||
				op.Method != http.MethodPost || op.Path != "/api/a:b%7Cc" || op.Query != "q=%2F.." ||
				!op.Inspected || op.WillInspect || op.Entry != gateway.EntryProxy || op.FlowID == "" || op.Identity.ID != "alice" || op.Port == 0 {
				t.Errorf("operation: %+v", op)
			}
			r, sent := e.up.last(t)
			if r.RequestURI != "/api/a:b%7Cc?q=%2F.." || sent != "hello" {
				t.Errorf("upstream got %q with %q", r.RequestURI, sent)
			}
			if h, _, _ := net.SplitHostPort(r.Host); h != gatewaytest.Host {
				t.Errorf("upstream host %q", r.Host)
			}
			for name := range header {
				if got := r.Header.Get(name); (name == "X-Keep") != (got != "") {
					t.Errorf("upstream header %s = %q", name, got)
				}
			}
			if r.Header.Get("Proxy-Authorization") != "" {
				t.Error("proxy credential forwarded")
			}
			s := e.ended(gateway.ProtocolHTTP)
			if s.Status != 200 || s.Code != "" || s.Sent != 5 || s.Received != 2 {
				t.Errorf("summary: %+v", s)
			}
		})
	}
}

func TestClientCredentialsKept(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{KeepClientCredentials: true})))
	c := e.client("alice")
	for range 2 {
		do(t, c, http.MethodGet, e.server.URL("/x"), nil, http.Header{"Authorization": {"Bearer own"}})
		r, _ := e.up.last(t)
		if got := r.Header.Get("Authorization"); got != "Bearer own" {
			t.Errorf("Authorization %q", got)
		}
	}
	// Each went over its own upstream connection.
	e.up.mu.Lock()
	defer e.up.mu.Unlock()
	if a, b := e.up.requests[0].RemoteAddr, e.up.requests[1].RemoteAddr; a == b {
		t.Errorf("upstream connection %s was reused", a)
	}
}

func TestRefusedRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	auth := "Proxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n"
	addr := e.server.Addr()
	tests := []struct {
		name, line, extra string
		status            int
		code              string
	}{
		{"origin form", "GET /x", "", 400, "bad_request"},
		{"https in absolute form", "GET https://" + addr + "/x", "", 400, "bad_request"},
		{"userinfo", "GET http://a@" + addr + "/x", "", 400, "invalid_host"},
		{"dot segment", "GET http://" + addr + "/a/../b", "", 400, "invalid_path"},
		{"encoded slash", "GET http://" + addr + "/a%2Fb", "", 400, "invalid_path"},
		{"number host", "GET http://127.1/x", "", 400, "invalid_host"},
		{"ip literal", "GET http://192.0.2.1/x", "", 403, "ip_literal"},
		{"connect ip literal", "CONNECT 192.0.2.1:443", "", 403, "ip_literal"},
		{"connect without port", "CONNECT example.com", "", 400, "invalid_host"},
		{"lower case method", "get http://" + addr + "/x", "", 403, "method_refused"},
		{"trace", "TRACE http://" + addr + "/x", "", 403, "method_refused"},
		{"websocket without connection upgrade", "GET http://" + addr + "/x", "Upgrade: websocket\r\n", 501, "upgrade_unsupported"},
		{"websocket as a post", "POST http://" + addr + "/x", "Connection: Upgrade\r\nUpgrade: websocket\r\nContent-Length: 0\r\n", 501, "upgrade_unsupported"},
		{"websocket and another", "GET http://" + addr + "/x", "Connection: Upgrade\r\nUpgrade: websocket, foo\r\n", 501, "upgrade_unsupported"},
		{"websocket with a body", "GET http://" + addr + "/x", "Connection: Upgrade\r\nUpgrade: websocket\r\nContent-Length: 2\r\n\r\nab", 400, "bad_request"},
		{"other upgrade", "GET http://" + addr + "/x", "Upgrade: h2c, foo\r\n", 501, "upgrade_unsupported"},
	}
	for _, tt := range tests {
		resp, body := e.raw(tt.line + " HTTP/1.1\r\nHost: " + addr + "\r\n" + auth + tt.extra + "\r\n")
		if resp.StatusCode != tt.status || refusalCode(body) != tt.code {
			t.Errorf("%s: got %d %q, want %d %q", tt.name, resp.StatusCode, body, tt.status, tt.code)
		}
	}
	if n := e.up.count(); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
	// An h2c offer is ignored, as a server may.
	resp, _ := e.raw("GET http://" + addr + "/x HTTP/1.1\r\nHost: " + addr + "\r\n" + auth +
		"Connection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABk\r\n\r\n")
	if r, _ := e.up.last(t); resp.StatusCode != http.StatusOK || r.Header.Get("Upgrade") != "" {
		t.Errorf("h2c: %d, upgrade %q", resp.StatusCode, r.Header.Get("Upgrade"))
	}
}

func TestNamesMustAgree(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	addr := e.server.TLSAddr()
	_, port, _ := net.SplitHostPort(addr)
	tests := []struct {
		name, sni, host, target string
		status                  int
		code                    string
	}{
		{"all agree", gatewaytest.Host, addr, "/x", 200, ""},
		{"spelling differs", "API.example.com", "Api.Example.Com.:" + port, "/x", 200, ""},
		{"wrong SNI", gatewaytest.OtherHost, addr, "/x", 421, "misdirected"},
		{"no SNI", "", addr, "/x", 421, "misdirected"},
		{"wrong Host", gatewaytest.Host, gatewaytest.OtherHost + ":" + port, "/x", 421, "misdirected"},
		{"wrong port", gatewaytest.Host, gatewaytest.Host + ":1", "/x", 421, "misdirected"},
		{"default port", gatewaytest.Host, gatewaytest.Host, "/x", 421, "misdirected"},
		{"absolute form", gatewaytest.Host, addr, "https://" + addr + "/x", 400, "bad_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn, reply := e.connect("alice", addr)
			if reply.StatusCode != http.StatusOK {
				t.Fatalf("CONNECT: %d", reply.StatusCode)
			}
			tc := tlsClient(t, conn, tt.sni)
			resp, body := send(t, tc, "GET "+tt.target+" HTTP/1.1\r\nHost: "+tt.host+"\r\n\r\n")
			if resp.StatusCode != tt.status || (tt.code != "" && refusalCode(body) != tt.code) {
				t.Errorf("got %d %q, want %d %q", resp.StatusCode, body, tt.status, tt.code)
			}
		})
	}
}

func TestPrivateAddressRefusedAtDial(t *testing.T) {
	t.Parallel()
	for name, addr := range map[string]netip.Addr{
		"loopback": netip.MustParseAddr("127.0.0.1"),
		"private":  netip.MustParseAddr("10.0.0.1"),
		"metadata": netip.MustParseAddr("169.254.169.254"),
		"mapped":   netip.MustParseAddr("::ffff:127.0.0.1"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := []gateway.Option{
				gateway.WithResolver(gatewaytest.Resolver{gatewaytest.Host: {addr}}),
				gateway.WithNetPolicy(netpolicy.Policy{}),
			}
			e := newEnv(t, opts...)
			c := e.client("alice")
			for _, url := range []string{e.server.PlainURL("/x"), e.server.URL("/x")} {
				resp, body := get(t, c, url)
				wantRefusal(t, resp, body, 403, "address_blocked")
			}

			tunnel := newEnv(t, append(opts, gateway.WithTLSMode(gateway.TLSPassthrough),
				gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Passthrough: true})))...)
			_, reply := tunnel.connect("alice", tunnel.server.TLSAddr())
			body, _ := io.ReadAll(reply.Body)
			wantRefusal(t, reply, string(body), 403, "address_blocked")
			if e.up.count() != 0 || tunnel.up.count() != 0 {
				t.Error("the upstream was reached")
			}
		})
	}
}

func TestUpstreamCertificateIsAlwaysVerified(t *testing.T) {
	t.Parallel()
	loopback := netip.MustParseAddr("127.0.0.1")
	allow := []netip.Prefix{netip.PrefixFrom(loopback, 32)}
	t.Run("unknown authority", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithNetPolicy(netpolicy.Policy{AllowPrefixes: allow}))
		resp, body := get(t, e.client("alice"), e.server.URL("/x"))
		wantRefusal(t, resp, body, 502, "upstream_error")
		if e.up.count() != 0 {
			t.Error("the upstream was reached")
		}
	})
	t.Run("wrong name", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithResolver(gatewaytest.Resolver{"wrong.test": {loopback}}))
		_, port, _ := net.SplitHostPort(e.server.TLSAddr())
		resp, body := get(t, e.client("alice"), "https://wrong.test:"+port+"/x")
		wantRefusal(t, resp, body, 502, "upstream_error")
		if e.up.count() != 0 {
			t.Error("the upstream was reached")
		}
	})
	t.Run("unknown name", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		resp, body := get(t, e.client("alice"), "http://nowhere.test/x")
		wantRefusal(t, resp, body, 502, "upstream_error")
	})
}

func TestBodyLimits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		limit  int64
		body   string
		length bool // declare the length
		status int
	}{
		{"at the limit", 8, "12345678", true, 200},
		{"over, declared", 8, "123456789", true, 413},
		{"at the limit, chunked", 8, "12345678", false, 200},
		{"over, chunked", 8, "123456789", false, 413},
		{"gateway default", 0, strings.Repeat("x", 101), true, 413},
		{"none allowed", -1, "x", true, 413},
		{"none allowed, none sent", -1, "", true, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithMaxBody(100),
				gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{MaxBody: tt.limit})))
			var body io.Reader = strings.NewReader(tt.body)
			if !tt.length {
				body = io.MultiReader(body)
			}
			resp, got := do(t, e.client("alice"), http.MethodPost, e.server.URL("/x"), body, nil)
			if resp.StatusCode != tt.status {
				t.Fatalf("got %d %q, want %d", resp.StatusCode, got, tt.status)
			}
			if tt.status == 200 {
				if _, sent := e.up.last(t); sent != tt.body {
					t.Errorf("upstream got %q", sent)
				}
			} else if e.up.count() != 0 {
				// An unknown length may reach the upstream in part,
				// never as a complete request.
				if _, sent := e.up.last(t); sent == tt.body {
					t.Error("the whole body reached the upstream")
				}
			}
		})
	}
}

func TestBodyDigest(t *testing.T) {
	t.Parallel()
	type result struct {
		sum [32]byte
		err error
	}
	tests := []struct {
		name    string
		body    string
		max     int64
		length  bool
		tooLong bool
	}{
		{"absent", "", 10, true, false},
		{"short", "hello", 10, true, false},
		{"exact", "hello", 5, true, false},
		{"chunked", "hello", 5, false, false},
		{"too long", "hello!", 5, true, true},
		{"too long, chunked", "hello!", 5, false, true},
		{"beyond the gateway bound", strings.Repeat("x", 20), 1 << 20, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			results := make(chan result, 1)
			var later func(context.Context, int64) ([32]byte, error)
			decider := gatewaytest.NewDecider(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				if op.Protocol == gateway.ProtocolConnect {
					return gateway.Verdict{Allow: true}, nil
				}
				sum, err := op.BodyDigest(ctx, tt.max)
				if err == nil {
					// A second call gives the same answer.
					if again, err2 := op.BodyDigest(ctx, tt.max); err2 != nil || again != sum {
						t.Errorf("second call: %v", err2)
					}
				}
				later = op.BodyDigest
				results <- result{sum, err}
				return gateway.Verdict{Allow: true}, nil
			})
			e := newEnv(t, gateway.WithDecider(decider), gateway.WithMaxBufferedBody(16))
			var body io.Reader = strings.NewReader(tt.body)
			if !tt.length {
				body = io.MultiReader(body)
			}
			resp, _ := do(t, e.client("alice"), http.MethodPost, e.server.URL("/x"), body, nil)
			got := <-results
			switch {
			case tt.tooLong:
				if !errors.Is(got.err, gateway.ErrBodyTooLarge) {
					t.Errorf("error %v", got.err)
				}
			case got.err != nil || got.sum != sha256.Sum256([]byte(tt.body)):
				t.Errorf("digest %x, %v", got.sum, got.err)
			}
			if _, sent := e.up.last(t); resp.StatusCode != http.StatusOK || sent != tt.body {
				t.Errorf("status %d, upstream got %q", resp.StatusCode, sent)
			}
			if _, err := later(t.Context(), 100); err == nil {
				t.Error("BodyDigest worked after Decide returned")
			}
		})
	}
}

func TestFlowLimits(t *testing.T) {
	t.Parallel()
	for name, opt := range map[string]gateway.Option{
		"per identity": gateway.WithMaxFlows(1),
		"total":        gateway.WithMaxTotalFlows(1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, opt)
			stream := openStream(t, e.client("alice"), e.server.PlainURL("/stream"))
			if n := e.gateway.Stats().Flows; n != 1 {
				t.Fatalf("%d flows", n)
			}

			resp, body := get(t, e.client("alice"), e.server.PlainURL("/x"))
			wantRefusal(t, resp, body, 429, "too_many_flows")
			for _, ev := range e.audit.Events() {
				if ev.Reason == "too_many_flows" {
					t.Errorf("audited: %+v", ev)
				}
			}
			resp, _ = get(t, e.client("bob"), e.server.PlainURL("/x"))
			if want := map[string]int{"per identity": 200, "total": 429}[name]; resp.StatusCode != want {
				t.Errorf("another identity: %d, want %d", resp.StatusCode, want)
			}

			close(e.up.release)
			if rest, err := io.ReadAll(stream); err != nil || string(rest) != "last\n" {
				t.Fatalf("rest %q, %v", rest, err)
			}
			e.ended(gateway.ProtocolHTTP)
		})
	}
}

// openStream starts a download and reads its first line.
func openStream(t *testing.T, c *http.Client, url string) io.Reader {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	first := make([]byte, len("first\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("status %d: %v", resp.StatusCode, err)
	}
	return resp.Body
}
