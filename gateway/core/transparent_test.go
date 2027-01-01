//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

func TestTransparentTLSIsInspected(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	port := portOf(t, e.server.TLSAddr())
	s := serve(t, e.gateway, port, on(port, gateway.ServiceTLS))
	resp, body := get(t, s.client(t, &tls.Config{RootCAs: e.ca.Pool(), MinVersion: tls.VersionTLS12}), e.server.URL("/x?q=1"))
	if resp.StatusCode != http.StatusOK || body != "ok" || resp.ProtoMajor != 2 {
		t.Fatalf("got %d %q over HTTP/%d", resp.StatusCode, body, resp.ProtoMajor)
	}
	calls := e.decider.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d decisions", len(calls))
	}
	connection, request := calls[0].Operation, calls[1].Operation
	if connection.Protocol != gateway.ProtocolConnect || connection.Entry != gateway.EntryTransparent ||
		connection.Host != gatewaytest.Host || connection.Port != port || !connection.WillInspect || connection.Method != "" {
		t.Errorf("connection: %+v", connection)
	}
	if request.Protocol != gateway.ProtocolHTTP || request.Entry != gateway.EntryTransparent || request.Scheme != "https" ||
		request.Host != gatewaytest.Host || request.Port != port || request.Path != "/x" || request.Query != "q=1" {
		t.Errorf("request: %+v", request)
	}
	for _, event := range e.audit.Events() {
		if event.Details["entry"] != "transparent" {
			t.Errorf("%s: entry %v", event.Action, event.Details["entry"])
		}
		if event.Meta.IP != netip.MustParseAddr("127.0.0.1") {
			t.Errorf("%s: address %v", event.Action, event.Meta.IP)
		}
	}
}

func TestTransparentHTTP(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	port := portOf(t, e.server.Addr())
	s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
	c := s.client(t, nil)
	resp, body := get(t, c, e.server.PlainURL("/x"))
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	// One connection, each request decided on its own.
	get(t, c, e.server.PlainURL("/y"))
	calls := e.decider.Calls()
	if len(calls) != 2 || calls[0].Operation.Entry != gateway.EntryTransparent || calls[1].Operation.Path != "/y" ||
		calls[0].Operation.Scheme != "http" || calls[0].Operation.Port != port {
		t.Errorf("calls: %+v", calls)
	}
	if n := s.l.accepted.Load(); n != 1 {
		t.Errorf("%d connections", n)
	}

	auth := "Host: " + e.server.Addr() + "\r\n"
	for _, tt := range []struct {
		name, request string
		status        int
		code          string
	}{
		{"absolute form", "GET http://" + e.server.Addr() + "/x HTTP/1.1\r\n" + auth, 400, "bad_request"},
		{"connect", "CONNECT " + e.server.Addr() + " HTTP/1.1\r\n" + auth, 400, "bad_request"},
		{"another port", "GET /x HTTP/1.1\r\nHost: " + gatewaytest.Host + ":1\r\n", 421, "misdirected"},
		{"default port", "GET /x HTTP/1.1\r\nHost: " + gatewaytest.Host + "\r\n", 421, "misdirected"},
		{"ip literal", fmt.Sprintf("GET /x HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n", port), 403, "ip_literal"},
		{"no host", "GET /x HTTP/1.0\r\n", 400, "invalid_host"},
		{"dot segment", "GET /a/../b HTTP/1.1\r\n" + auth, 400, "invalid_path"},
	} {
		resp, body := send(t, s.dial(t), tt.request+"\r\n")
		if resp.StatusCode != tt.status || refusalCode(body) != tt.code {
			t.Errorf("%s: got %d %q, want %d %q", tt.name, resp.StatusCode, body, tt.status, tt.code)
		}
	}
	if n := e.up.count(); n != 2 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// An IP literal is refused on a transparent listener also when the proxy
// accepts it.
func TestTransparentNeverTakesAnAddress(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t, gateway.WithIPLiterals())
	port := portOf(t, e.server.Addr())
	s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
	resp, body := send(t, s.dial(t), fmt.Sprintf("GET /x HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", port))
	wantRefusal(t, resp, body, http.StatusForbidden, "ip_literal")
}

// The same policy gives the same verdicts to a proxy client and to one that
// knows of no proxy.
func TestSameVerdictsThroughProxyAndTransparent(t *testing.T) {
	t.Parallel()
	policy := func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		switch {
		case op.Host != gatewaytest.Host:
			return gateway.Verdict{Reason: "unknown host"}, nil
		case op.Protocol == gateway.ProtocolConnect:
			return gateway.Verdict{Allow: true}, nil
		case op.Path == "/error":
			return gateway.Verdict{}, errors.New("stale")
		case op.Path == "/code":
			return gateway.Verdict{Code: "approval_required", Reason: "ask", Details: map[string]string{"id": "a1"}}, nil
		case op.Method == http.MethodPost && op.Path == "/small":
			return gateway.Verdict{Allow: true, MaxBody: 2}, nil
		case op.Method == http.MethodGet && op.Path == "/read":
			return gateway.Verdict{Allow: true}, nil
		}
		return gateway.Verdict{Reason: "read only"}, nil
	}
	table := []struct{ method, host, path, body string }{
		{"GET", gatewaytest.Host, "/read", ""},
		{"POST", gatewaytest.Host, "/read", "x"},
		{"GET", gatewaytest.Host, "/other", ""},
		{"GET", gatewaytest.Host, "/code", ""},
		{"GET", gatewaytest.Host, "/error", ""},
		{"POST", gatewaytest.Host, "/small", "ab"},
		{"POST", gatewaytest.Host, "/small", "abc"},
		{"GET", gatewaytest.Host, "/a/%2e%2e/b", ""},
		{"GET", gatewaytest.OtherHost, "/read", ""},
	}
	for _, scheme := range []string{"https", "http"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			e := transparentEnv(t)
			e.decider.Set(policy)
			address := e.server.Addr()
			service := gateway.ServiceHTTP
			if scheme == "https" {
				address, service = e.server.TLSAddr(), gateway.ServiceTLS
			}
			port := portOf(t, address)
			s := serve(t, e.gateway, port, on(port, service))
			proxy := e.client("alice")
			direct := s.client(t, &tls.Config{RootCAs: e.ca.Pool(), MinVersion: tls.VersionTLS12})
			for _, row := range table {
				url := fmt.Sprintf("%s://%s:%d%s", scheme, row.host, port, row.path)
				var answers, operations [2]string
				var reached [2]int
				for i, c := range []*http.Client{proxy, direct} {
					decided, before := len(e.decider.Calls()), e.up.count()
					answers[i] = answer(t, c, row.method, url, row.body)
					reached[i] = e.up.count() - before
					for _, call := range e.decider.Calls()[decided:] {
						op := call.Operation
						// A client keeps connections, so how many
						// connections are decided may differ.
						if op.Protocol == gateway.ProtocolHTTP {
							operations[i] += fmt.Sprintf("%s %s %s:%d %s %s?%s;", op.Protocol, op.Scheme, op.Host, op.Port, op.Method, op.Path, op.Query)
						}
					}
				}
				if answers[0] != answers[1] || reached[0] != reached[1] || operations[0] != operations[1] {
					t.Errorf("%s %s: proxy %q %d %q, transparent %q %d %q", row.method, url,
						answers[0], reached[0], operations[0], answers[1], reached[1], operations[1])
				}
			}
		})
	}
}

// answer is what a client gets; a refused connection is its failure.
func answer(t *testing.T, c *http.Client, method, url, body string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "no connection"
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	// A proxy client learns of a refused connection as a failed request.
	return fmt.Sprintf("%d %s", resp.StatusCode, b)
}

func TestIdentityComesOnlyFromTheConnAuthenticator(t *testing.T) {
	t.Parallel()
	identify := func(id gateway.Identity, err error) gateway.ConnAuthenticator {
		return gateway.ConnAuthenticatorFunc(func(context.Context, net.Conn) (gateway.Identity, error) { return id, err })
	}
	for name, authenticator := range map[string]gateway.ConnAuthenticator{
		"none":    nil,
		"error":   identify(gateway.Identity{ID: "alice"}, errors.New("no")),
		"no ID":   identify(gateway.Identity{}, nil),
		"expired": identify(gateway.Identity{ID: "alice", ExpiresAt: time.Unix(1, 0)}, nil),
		"panic": gateway.ConnAuthenticatorFunc(func(context.Context, net.Conn) (gateway.Identity, error) {
			panic("boom")
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// newEnv has an Authenticator that knows alice.
			e := newEnv(t, gateway.WithConnAuthenticator(authenticator))
			port := portOf(t, e.server.Addr())
			s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
			conn := s.dial(t)
			_, _ = fmt.Fprintf(conn, "GET /x HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n", e.server.Addr())
			if got, _ := io.ReadAll(conn); len(got) != 0 {
				t.Errorf("answered %q", got)
			}
			if got := e.ended(""); got.Code != "unauthenticated" {
				t.Errorf("code %q", got.Code)
			}
			if e.up.count() != 0 || len(e.decider.Calls()) != 0 {
				t.Error("an unknown client was served")
			}
		})
	}

	t.Run("the connection itself", func(t *testing.T) {
		t.Parallel()
		got := make(chan net.Conn, 1)
		e := newEnv(t, gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
			func(_ context.Context, c net.Conn) (gateway.Identity, error) {
				got <- c
				return gateway.Identity{ID: "by-arrival"}, nil
			})))
		port := portOf(t, e.server.Addr())
		s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
		// Proxy credentials of another name change nothing and go no further.
		resp, _ := send(t, s.dial(t), "GET /x HTTP/1.1\r\nHost: "+e.server.Addr()+"\r\nProxy-Authorization: Basic Ym9iOmJvYg==\r\n\r\n")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if c, ok := (<-got).(*portConn); !ok {
			t.Errorf("authenticated %T", c)
		}
		if id := e.decider.Calls()[0].Operation.Identity.ID; id != "by-arrival" {
			t.Errorf("identity %q", id)
		}
		if r, _ := e.up.last(t); r.Header.Get("Proxy-Authorization") != "" {
			t.Error("proxy credentials went upstream")
		}
	})
}

func TestPortsAreConfiguredNotGuessed(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	s := serve(t, e.gateway, 8443, gateway.Transparent{})
	conn := s.dial(t)
	_, _ = io.WriteString(conn, "GET /x HTTP/1.1\r\nHost: x\r\n\r\n")
	if got, _ := io.ReadAll(conn); len(got) != 0 {
		t.Errorf("answered %q", got)
	}
	if got := e.ended(""); got.Code != "no_service" || got.Operation.Port != 8443 {
		t.Errorf("summary %+v", got)
	}
}

func TestDefaultServices(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	plain := serve(t, e.gateway, 80, gateway.Transparent{})
	secure := serve(t, e.gateway, 443, gateway.Transparent{})
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return gateway.Verdict{}, nil })
	resp, body := send(t, plain.dial(t), "GET /x HTTP/1.1\r\nHost: "+gatewaytest.Host+"\r\n\r\n")
	wantRefusal(t, resp, body, http.StatusForbidden, "denied")
	if _, err := secure.tlsTo(t, e.caConfig(gatewaytest.Host)); err == nil {
		t.Error("a refused connection was served")
	}
	for _, call := range e.decider.Calls() {
		if p := call.Operation.Port; p != 80 && p != 443 {
			t.Errorf("port %d", p)
		}
	}
}

func TestBadTransparentConfiguration(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t)
	for name, plan := range map[string]gateway.Transparent{
		"service":        {Services: map[uint16]gateway.Service{443: 0}},
		"unknown":        {Services: map[uint16]gateway.Service{443: 9}},
		"port zero":      {Services: map[uint16]gateway.Service{0: gateway.ServiceTLS}},
		"no target port": {Forwards: map[uint16]string{22: "example.com"}},
		"bad target":     {Forwards: map[uint16]string{22: "exa mple.com:22"}},
		"forward zero":   {Forwards: map[uint16]string{0: "example.com:22"}},
		"both": {
			Services: map[uint16]gateway.Service{22: gateway.ServiceTLS},
			Forwards: map[uint16]string{22: "example.com:22"},
		},
	} {
		l := listen(t)
		if err := e.gateway.ServeTransparent(t.Context(), l, plan); !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
		// The listener was not taken.
		if err := l.Close(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestZeroGatewayRefusesTransparentConnections(t *testing.T) {
	t.Parallel()
	var g gateway.Gateway
	s := serve(t, &g, 443, gateway.Transparent{})
	if _, err := s.tlsTo(t, &tls.Config{ServerName: "example.com", MinVersion: tls.VersionTLS12}); err == nil {
		t.Error("served")
	}
}

// server answers each connection with a greeting, as SSH and many databases
// do, and then echoes.
func greeter(t *testing.T) *counterAddr {
	t.Helper()
	l := listen(t)
	var done sync.WaitGroup
	done.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			done.Go(func() {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "hello\n")
				_, _ = io.Copy(c, c)
			})
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		done.Wait()
	})
	return &counterAddr{port: portOf(t, l.Addr().String())}
}

type counterAddr struct{ port uint16 }

func (c *counterAddr) target() string { return fmt.Sprintf("%s:%d", gatewaytest.Host, c.port) }

func TestForward(t *testing.T) {
	t.Parallel()
	up := greeter(t)
	listed, err := gateway.HostList(up.target())
	if err != nil {
		t.Fatal(err)
	}
	e := transparentEnv(t, gateway.WithTunnelExceptions(listed))
	e.decider.Set(allowTunnels)
	s := serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: up.target()}})

	conn := s.dial(t)
	r := bufio.NewReader(conn)
	if line, err := r.ReadString('\n'); err != nil || line != "hello\n" {
		t.Fatalf("greeting %q, %v", line, err)
	}
	_, _ = io.WriteString(conn, "ping\n")
	if line, err := r.ReadString('\n'); err != nil || line != "ping\n" {
		t.Fatalf("echo %q, %v", line, err)
	}
	_ = conn.Close()
	op := e.decider.Calls()[0].Operation
	if op.Protocol != gateway.ProtocolConnect || op.Entry != gateway.EntryForward || op.WillInspect ||
		op.Host != gatewaytest.Host || op.Port != up.port {
		t.Errorf("operation %+v", op)
	}
	if got := e.ended(gateway.ProtocolConnect); got.Status != http.StatusOK || got.Sent != 5 || got.Received != 11 {
		t.Errorf("summary %+v", got)
	}
}
