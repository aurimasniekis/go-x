//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// echo is a server that is not TLS: what comes back went through untouched.
type echo struct {
	l        net.Listener
	accepted atomic.Int32
	done     sync.WaitGroup
}

func newEcho(t *testing.T) *echo {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := &echo{l: l}
	e.done.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			e.accepted.Add(1)
			e.done.Go(func() {
				_, _ = io.Copy(c, c)
				_ = c.Close()
			})
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		e.done.Wait()
	})
	return e
}

type setup struct {
	mode                         gateway.TLSMode
	excepted                     bool
	verdict                      gateway.Verdict
	decideError, certError       bool
	recorder, brokenSink, optOut bool
}

// passes is every condition for bytes to reach a destination unseen.
func (s setup) passes() bool {
	v := s.verdict
	recorded := s.recorder && !s.brokenSink || !v.AuditRequired && (s.recorder || v.Credential == "")
	return !s.decideError && v.Allow && v.Passthrough && v.Credential == "" && v.MaxBody == 0 &&
		(s.mode != gateway.TLSRequired || s.excepted) && recorded
}

// Over random configurations, verdicts and failures, nothing reaches an
// upstream without an inspected request unless every condition for a tunnel
// held.
func TestNoBytesPassUnseenWithoutEveryCondition(t *testing.T) {
	t.Parallel()
	upstream := newEcho(t)
	ca := gatewaytest.NewCA(t)
	_, port, _ := net.SplitHostPort(upstream.l.Addr().String())
	target := net.JoinHostPort(gatewaytest.Host, port)
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a repeatable sequence
	coin := func() bool { return random.IntN(2) == 0 }
	rarely := func() bool { return random.IntN(6) == 0 }
	tunnels := 0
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
		certificates := gateway.Certificates(ca)
		if s.certError {
			certificates = broken{errors.New("injected")}
		}
		opts := []gateway.Option{
			gateway.WithAuthenticator(gatewaytest.Authenticator{"alice": {ID: "alice"}}),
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
		g, err := gateway.New(opts...)
		if err != nil {
			t.Fatal(err)
		}
		before := upstream.accepted.Load()
		tunneled := probe(t, g, target)
		if tunneled {
			tunnels++
		}
		if tunneled != s.passes() || !s.passes() && upstream.accepted.Load() != before {
			t.Fatalf("case %d %+v: tunneled %v, %d upstream connections", i, s, tunneled, upstream.accepted.Load()-before)
		}
	}
	if tunnels < 20 {
		t.Fatalf("only %d cases tunneled: the test proves little", tunnels)
	}
}

// probe sends bytes after a CONNECT and reports whether they came back.
func probe(t *testing.T, g *gateway.Gateway, target string) bool {
	t.Helper()
	proxy := gatewaytest.NewServer(t, g)
	e := &env{t: t, proxy: proxy}
	conn, reply := e.connect("alice", target)
	defer func() {
		_ = conn.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_ = g.Shutdown(ctx)
	}()
	if reply.StatusCode != http.StatusOK {
		return false
	}
	const ping = "ping, which is not TLS\n"
	if _, err := io.WriteString(conn, ping); err != nil {
		return false
	}
	got := make([]byte, len(ping))
	if _, err := io.ReadFull(conn, got); err != nil {
		return false
	}
	return string(got) == ping
}
