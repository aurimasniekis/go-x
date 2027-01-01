package egress_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func webSocketAllow() policy.Obligation { return obligation(egress.ObligationWebSocket, nil) }

const toHost = "action == \"http.request\" && destination.host == \"api.example.com\""

func upgradeOp() gateway.Operation {
	op := requestOp("GET", "/ws")
	op.Protocol = gateway.ProtocolWebSocket
	return op
}

func socketRules(tb testing.TB, extra ...policy.Obligation) *egress.Rules {
	tb.Helper()
	return compile(tb, grant(pol("api", allow("ws", toHost, append([]policy.Obligation{webSocketAllow()}, extra...)...))))
}

func TestWebSocketNeedsAnExplicitRule(t *testing.T) {
	t.Parallel()
	plain := grant(pol("api", allow("a", toHost)))
	limit := obligation(egress.ObligationBodyLimit, map[string]any{"max": 10})
	cases := []struct {
		name      string
		rules     *egress.Rules
		emergency []policy.Policy
		allow     bool
		code      string
	}{
		{name: "ordinary allow", rules: compile(t, plain), code: egress.CodeWebSocket},
		{name: "allow of everything", rules: compile(t, grant(pol("api", allow("a", "")))), code: egress.CodeWebSocket},
		{name: "explicit", rules: socketRules(t), allow: true},
		{name: "explicit in another grant", rules: compile(t, grant(pol("api", allow("a", toHost)), pol("ws", allow("w", toHost+" && request.path == \"/ws\"", webSocketAllow())))), allow: true},
		{name: "explicit for another path", rules: compile(t, grant(pol("api", allow("a", toHost), allow("w", toHost+" && request.path == \"/other\"", webSocketAllow())))), code: egress.CodeWebSocket},
		{name: "emergency deny", rules: socketRules(t), emergency: []policy.Policy{pol("stop", deny("d", "destination.host == \"api.example.com\""))}, code: egress.CodeDenied},
		{name: "body limit", rules: socketRules(t, limit), code: egress.CodeWebSocket},
		{name: "body limit of the emergency document", rules: socketRules(t), emergency: []policy.Policy{pol("l", allow("l", "action == \"http.request\"", limit))}, code: egress.CodeWebSocket},
		{name: "nothing allows the request", rules: compile(t, grant()), code: egress.CodeDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := egress.New(serve(tc.rules), serve(emergency(t, tc.emergency...)))
			if err != nil {
				t.Fatal(err)
			}
			for _, first := range []bool{true, false} {
				v := decide(t, d, upgradeOp(), first)
				if v.Allow != tc.allow || v.Upgrade != tc.allow || v.Code != tc.code {
					t.Errorf("first %v: allow %v, upgrade %v, code %q", first, v.Allow, v.Upgrade, v.Code)
				}
			}
			if v := decide(t, d, requestOp("GET", "/ws"), true); v.Upgrade {
				t.Error("an ordinary request may upgrade")
			}
		})
	}
}

func TestWebSocketRuleInAGuardLayer(t *testing.T) {
	t.Parallel()
	p := pol("p", allow("a", "", webSocketAllow()))
	if _, err := egress.CompileEmergency(t.Context(), []policy.Policy{p}); !errors.Is(err, egress.ErrInvalidRules) {
		t.Errorf("emergency document: %v", err)
	}
	_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{guard("g", p)}})
	if !errors.Is(err, egress.ErrInvalidRules) {
		t.Errorf("guard layer: %v", err)
	}
}

func TestWebSocketCannotBeTunneled(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("api", allow("a", "destination.host == \"api.example.com\"", tlsMode(egress.TLSPassthrough), webSocketAllow())))),
		egress.WithTLSMode(gateway.TLSSelective))
	if v := decide(t, d, connectOp(host), true); v.Code != egress.CodeTunnel {
		t.Errorf("got %+v", v)
	}
}

func TestWebSocketWarning(t *testing.T) {
	t.Parallel()
	rules := compile(t, grant(pol("api", allow("w", "action == \"network.connect\"", webSocketAllow()))))
	want := []string{`layer "grants", policy "api", rule "w": on network.connect websocket.allow has no effect`}
	if got := rules.Warnings(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

// An approval, a credential and an audit demand apply to an upgrade, and an
// approval of the plain request does not cover it.
func TestWebSocketApproval(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rules := compile(t, grant(pol("api", rule("w", toHost, policy.EffectRequireApproval,
		approvers("maintainers"), credentialUse("api/a"), webSocketAllow()))))
	d := decider(t, rules, egress.WithApprovals(m))

	plain := requestOp("GET", "/ws")
	id := decide(t, d, plain, true).Details[egress.DetailApprovalID]
	approve(t, m, id, "maria")

	op := upgradeOp()
	v := decide(t, d, op, true)
	other := v.Details[egress.DetailApprovalID]
	if v.Allow || v.Code != egress.CodeApprovalRequired || other == id {
		t.Fatalf("the approval of the request covers the upgrade: %+v", v)
	}
	filed, err := m.Get(t.Context(), other)
	if err != nil || filed.Operation.Parameters["protocol"] != "websocket" {
		t.Fatalf("filed %v, %v", filed.Operation.Parameters, err)
	}
	approve(t, m, other, "maria")
	for _, first := range []bool{true, false} {
		v = decide(t, d, op, first)
		if !v.Allow || !v.Upgrade || !v.AuditRequired || v.Credential != "api/a" {
			t.Fatalf("first %v: %+v", first, v)
		}
	}
}

// The same operation gets the same verdict however the client reached the
// gateway.
func TestEntryChangesNoAnswer(t *testing.T) {
	t.Parallel()
	here := "destination.host == \"api.example.com\""
	rules := map[string]*egress.Rules{
		"nothing":     compile(t, grant()),
		"allow":       compile(t, grant(pol("p", allow("a", here)))),
		"credential":  compile(t, grant(pol("p", allow("a", here, credentialUse("api/a"))))),
		"websocket":   socketRules(t),
		"passthrough": compile(t, grant(pol("p", allow("a", "action == \"network.connect\" && "+here, tlsMode(egress.TLSPassthrough))))),
		"approval":    compile(t, grant(pol("p", rule("a", here, policy.EffectRequireApproval, approvers("maintainers"))))),
	}
	ops := map[string]gateway.Operation{"connect": connectOp(host), "request": requestOp("GET", "/"), "upgrade": upgradeOp()}
	modes := []gateway.TLSMode{gateway.TLSRequired, gateway.TLSSelective, gateway.TLSPassthrough, gateway.TLSDisabled}
	for name, r := range rules {
		for _, mode := range modes {
			d := decider(t, r, egress.WithTLSMode(mode))
			for kind, op := range ops {
				want := decide(t, d, op, true)
				entries := []gateway.Entry{gateway.EntryTransparent}
				if op.Protocol == gateway.ProtocolConnect {
					entries = append(entries, gateway.EntryForward)
				}
				for _, entry := range entries {
					op.Entry = entry
					if got := decide(t, d, op, true); !reflect.DeepEqual(got, want) {
						t.Errorf("%s, mode %d, %s, %s: %+v, through the proxy %+v", name, mode, kind, entry, got, want)
					}
				}
			}
		}
	}
	d := decider(t, rules["allow"])
	for _, op := range []gateway.Operation{requestOp("GET", "/"), upgradeOp()} {
		for _, entry := range []gateway.Entry{gateway.EntryForward, "", "other"} {
			op.Entry = entry
			if _, err := d.Decide(t.Context(), op, true); !errors.Is(err, egress.ErrUnsupported) {
				t.Errorf("%s over entry %q: %v", op.Protocol, entry, err)
			}
		}
	}
}

// echo upgrades and sends back every line.
func echo(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == "" {
		_, _ = io.WriteString(w, "ok")
		return
	}
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if rw.Flush() != nil {
		return
	}
	_, _ = io.Copy(conn, rw.Reader)
}

// upgrade sends an upgrade request over conn, which leads to the host, and
// returns the status and what follows the answer.
func upgrade(t *testing.T, conn net.Conn, hostPort string) (int, *bufio.Reader) {
	t.Helper()
	_, err := io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: "+hostPort+
		"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = resp.Body.Close()
	}
	return resp.StatusCode, r
}

func says(t *testing.T, conn net.Conn, r *bufio.Reader, line string) {
	t.Helper()
	if _, err := io.WriteString(conn, line+"\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ReadString('\n'); got != line+"\n" {
		t.Fatalf("read %q, %v", got, err)
	}
}

// dial connects to address, with a deadline for all that follows.
func dial(t *testing.T, address string) net.Conn {
	t.Helper()
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	return c
}

// tlsOver speaks TLS with the gateway's certificate for the host.
func (e *env) tlsOver(t *testing.T, c net.Conn) net.Conn {
	t.Helper()
	conn := tls.Client(c, &tls.Config{RootCAs: e.ca.Pool(), ServerName: "api.example.com", MinVersion: tls.VersionTLS12})
	if err := conn.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return conn
}

// through opens a connection to the host through the proxy and inside it the
// TLS of the gateway.
func (e *env) through(t *testing.T) net.Conn {
	t.Helper()
	proxy, err := url.Parse(e.proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := dial(t, proxy.Host)
	target := e.up.TLSAddr()
	_, err = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+
		"\r\nProxy-Authorization: Basic YWdlbnQ6YWdlbnQ=\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("CONNECT: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %d", resp.StatusCode)
	}
	return e.tlsOver(t, c)
}

// A WebSocket is refused without the explicit rule, runs with it and is cut
// when the rule is withdrawn or a body limit appears.
func TestWebSocketThroughTheGateway(t *testing.T) {
	t.Parallel()
	ordinary := func(t *testing.T) *egress.Rules {
		t.Helper()
		return compile(t, grant(pol("api", allow("a", toHost))))
	}
	cases := map[string]func(*testing.T) *egress.Rules{
		"rule withdrawn": ordinary,
		"body limit added": func(t *testing.T) *egress.Rules {
			t.Helper()
			return socketRules(t, obligation(egress.ObligationBodyLimit, map[string]any{"max": 1000}))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := serve(ordinary(t))
			d, err := egress.New(src, serve(emergency(t)))
			if err != nil {
				t.Fatal(err)
			}
			sink := &audit.MemorySink{}
			e := newEnv(t, d, echo, gateway.WithAudit(audit.New(sink)))

			if status, _ := upgrade(t, e.through(t), e.up.TLSAddr()); status != http.StatusForbidden || e.requests.Load() != 0 {
				t.Fatalf("without the rule: %d, %d requests upstream", status, e.requests.Load())
			}
			src.set(socketRules(t), nil)
			conn := e.through(t)
			status, r := upgrade(t, conn, e.up.TLSAddr())
			if status != http.StatusSwitchingProtocols {
				t.Fatalf("with the rule: %d", status)
			}
			says(t, conn, r, "one")
			e.gateway.Invalidate()
			says(t, conn, r, "two")

			src.set(change(t), nil)
			e.gateway.Invalidate()
			_, err = io.Copy(io.Discard, r)
			if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
				t.Fatalf("the connection stayed open: %v", err)
			}
		})
	}
}

// relayed reports, as a relay does, that each connection was opened to a port.
type relayed struct {
	net.Listener
	port uint16
}

type relayedConn struct {
	net.Conn
	port uint16
}

func (c relayedConn) LocalAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 9, 9, 9}), c.port))
}

func (l relayed) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return relayedConn{c, l.port}, nil
}

// serveTransparent serves a listener for the plan, whose connections say they
// were opened to port, and returns its address.
func (e *env) serveTransparent(t *testing.T, port uint16, plan gateway.Transparent) string {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- e.gateway.ServeTransparent(ctx, relayed{l, port}, plan) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; !errors.Is(err, context.Canceled) {
			t.Errorf("ServeTransparent: %v", err)
		}
	})
	return l.Addr().String()
}

func byAddress() gateway.Option {
	return gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
		func(context.Context, net.Conn) (gateway.Identity, error) { return identity(), nil }))
}

// get sends a plain request over c and returns the status.
func get(c net.Conn, hostPort, path string) (int, error) {
	if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: "+hostPort+"\r\n\r\n"); err != nil {
		return 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func TestTransparentThroughTheGateway(t *testing.T) {
	t.Parallel()
	src := serve(compile(t, grant(pol("api", allow("a", toHost+" && request.path != \"/no\"")))))
	d, err := egress.New(src, serve(emergency(t)))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, d, echo, byAddress())
	_, p, err := net.SplitHostPort(e.up.TLSAddr())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(n)
	address := e.serveTransparent(t, port, gateway.Transparent{Services: map[uint16]gateway.Service{port: gateway.ServiceTLS}})
	open := func() net.Conn { return e.tlsOver(t, dial(t, address)) }

	for path, want := range map[string]int{"/": http.StatusOK, "/no": http.StatusForbidden} {
		if status, err := get(open(), e.up.TLSAddr(), path); status != want {
			t.Errorf("GET %s: %d, %v", path, status, err)
		}
	}
	if status, _ := upgrade(t, open(), e.up.TLSAddr()); status != http.StatusForbidden {
		t.Errorf("upgrade without the rule: %d", status)
	}
	src.set(socketRules(t), nil)
	c := open()
	status, r := upgrade(t, c, e.up.TLSAddr())
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("with the rule: %d", status)
	}
	says(t, c, r, "hello")
}

// A forwarded port is a tunnel that a rule asks for, or nothing.
func TestForwardedThroughTheGateway(t *testing.T) {
	t.Parallel()
	src := serve(compile(t, grant(pol("api", allow("a", toHost)))))
	d, err := egress.New(src, serve(emergency(t)), egress.WithTLSMode(gateway.TLSSelective))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, d, echo, byAddress(), gateway.WithTLSMode(gateway.TLSSelective))
	const port = 5432
	address := e.serveTransparent(t, port, gateway.Transparent{
		Services: map[uint16]gateway.Service{},
		Forwards: map[uint16]string{port: e.up.Addr()},
	})
	if status, err := get(dial(t, address), e.up.Addr(), "/"); err == nil || e.requests.Load() != 0 {
		t.Errorf("without a tunnel rule: %d, %d requests upstream", status, e.requests.Load())
	}
	src.set(compile(t, grant(pol("api", allow("t",
		"action == \"network.connect\" && destination.host == \"api.example.com\"", tlsMode(egress.TLSPassthrough))))), nil)
	if status, err := get(dial(t, address), e.up.Addr(), "/"); status != http.StatusOK {
		t.Errorf("with a tunnel rule: %d, %v", status, err)
	}
}
