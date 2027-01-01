package gateway_test

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// Over random configurations, verdicts and failures, a transparent or
// forwarded connection reaches the upstream without an inspected request only
// when every condition for a tunnel held.
func TestNoBytesPassUnseenTransparently(t *testing.T) {
	t.Parallel()
	upstream := newCounter(t)
	ca := gatewaytest.NewCA(t)
	port := upstream.port(t)
	hello := helloFor(t, gatewaytest.Host)
	// The same hello with an encrypted_client_hello extension.
	hidden := captureECHHello(t, gatewaytest.Host)
	random := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // a repeatable sequence
	coin := func() bool { return random.IntN(2) == 0 }
	rarely := func() bool { return random.IntN(6) == 0 }
	tunnels, seen := 0, 0
	for i := range 600 {
		s := setup{
			mode:     gateway.TLSMode(random.IntN(4)),
			excepted: coin(),
			verdict: gateway.Verdict{
				Allow: !rarely(), Passthrough: !rarely(), AuditRequired: rarely(),
			},
			decideError: rarely(), certError: rarely(),
			recorder: !rarely(), brokenSink: rarely(), optOut: coin(),
		}
		if rarely() {
			s.verdict.Credential = "c"
		}
		if rarely() {
			s.verdict.MaxBody = []int64{-1, 1}[random.IntN(2)]
		}
		forward, ech, opaque, unknown := coin(), rarely(), coin(), rarely()
		certificates := gateway.Certificates(ca)
		if s.certError {
			certificates = broken{errors.New("injected")}
		}
		opts := []gateway.Option{
			gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
				func(context.Context, net.Conn) (gateway.Identity, error) {
					if unknown {
						return gateway.Identity{}, errors.New("unknown")
					}
					return gateway.Identity{ID: "alice"}, nil
				})),
			gateway.WithResolver(gatewaytest.Resolver{gatewaytest.Host: {netip.MustParseAddr("127.0.0.1")}}),
			gateway.WithNetPolicy(netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}),
			gateway.WithCertificates(certificates),
			gateway.WithCredentials(&credentials{}),
			gateway.WithTLSMode(s.mode),
			gateway.WithTunnelExceptions(func(gateway.Operation) bool { return s.excepted }),
			gateway.WithDecider(gateway.DeciderFunc(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				if s.decideError {
					return s.verdict, errors.New("injected")
				}
				return s.verdict, nil
			})),
		}
		if s.recorder {
			opts = append(opts, gateway.WithAudit(audit.New(&sink{broken: s.brokenSink})))
		}
		if s.optOut {
			opts = append(opts, gateway.WithUnauditedCredentials())
		}
		if opaque {
			opts = append(opts, gateway.WithOpaqueHello())
		}
		g, err := gateway.New(opts...)
		if err != nil {
			t.Fatal(err)
		}
		plan, sent := on(port, gateway.ServiceTLS), hello
		switch {
		case forward:
			plan = gateway.Transparent{Forwards: map[uint16]string{port: net.JoinHostPort(gatewaytest.Host, portText(port))}}
			sent = []byte("ping, which is not TLS\n")
		case ech:
			sent = hidden
		}
		passes := !unknown && s.passes() && (forward || !ech || opaque)

		before := upstream.connections(t)
		echoed := sendThrough(t, g, port, plan, sent)
		reached := upstream.connections(t) - before
		if reached > 0 {
			seen++
		}
		tunneled := echoed == string(sent)
		if tunneled {
			tunnels++
		}
		if tunneled != passes || reached != map[bool]int{true: 1}[passes] {
			t.Fatalf("case %d %+v forward=%v ech=%v opaque=%v unknown=%v: tunneled %v, %d upstream connections",
				i, s, forward, ech, opaque, unknown, tunneled, reached)
		}
	}
	if tunnels < 20 || seen != tunnels {
		t.Fatalf("%d cases tunneled, %d reached the upstream: the test proves little", tunnels, seen)
	}
}

// sendThrough opens a connection, sends bytes, ends its side and returns what
// came back before the gateway closed.
func sendThrough(t *testing.T, g *gateway.Gateway, port uint16, plan gateway.Transparent, sent []byte) string {
	t.Helper()
	l := &portListener{Listener: listen(t), port: port}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- g.ServeTransparent(ctx, l, plan) }()
	defer func() {
		cancel()
		if err := <-served; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	s := &transparent{addr: l.Addr().String()}
	conn := s.dial(t)
	defer func() { _ = conn.Close() }()
	// The gateway may refuse before all of it is written.
	_, _ = conn.Write(sent)
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("a %T", conn)
	}
	_ = tcp.CloseWrite()
	back, _ := io.ReadAll(conn)
	return string(back)
}
