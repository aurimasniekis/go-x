//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// counted counts what the gateway asks for a certificate and looks up.
type counted struct {
	ca                   gateway.Certificates
	certificates, lookup atomic.Int32
}

func (c *counted) Certificate(ctx context.Context, tenant, host string) (*tls.Certificate, error) {
	c.certificates.Add(1)
	return c.ca.Certificate(ctx, tenant, host)
}

func (c *counted) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	c.lookup.Add(1)
	return gatewaytest.Resolver{gatewaytest.Host: {netip.MustParseAddr("127.0.0.1")}}.LookupNetIP(ctx, network, host)
}

func TestNothingHappensForARefusedConnection(t *testing.T) {
	t.Parallel()
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	decisions := map[string]struct {
		decide gateway.DeciderFunc
		status int
		code   string
	}{
		"refused": {func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{}, nil
		}, 403, "denied"},
		"error": {func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{Allow: true}, errors.New("stale")
		}, 503, "decision_unavailable"},
		"panic": {func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			panic("boom")
		}, 503, "decision_unavailable"},
		"timeout": {func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			<-stuck
			return gateway.Verdict{Allow: true}, nil
		}, 503, "decision_unavailable"},
	}
	modes := []gateway.TLSMode{gateway.TLSRequired, gateway.TLSSelective, gateway.TLSPassthrough, gateway.TLSDisabled}
	for name, tt := range decisions {
		for _, mode := range modes {
			t.Run(name+" "+mode.String(), func(t *testing.T) {
				t.Parallel()
				seen := &counted{ca: gatewaytest.NewCA(t)}
				options := []gateway.Option{
					gateway.WithCertificates(seen), gateway.WithResolver(seen),
					gateway.WithTLSMode(mode), gateway.WithDecider(tt.decide),
				}
				// Only the Decider that never answers needs a short limit: the
				// others must not run into it on a slow machine.
				if name == "timeout" {
					options = append(options, gateway.WithDecideTimeout(time.Second))
				}
				e := newEnv(t, options...)
				_, reply := e.connect("alice", e.server.TLSAddr())
				body, _ := io.ReadAll(reply.Body)
				wantRefusal(t, reply, string(body), tt.status, tt.code)
				if c, l := seen.certificates.Load(), seen.lookup.Load(); c != 0 || l != 0 || e.up.count() != 0 {
					t.Errorf("%d certificates, %d lookups, %d requests", c, l, e.up.count())
				}
			})
		}
	}
}

func TestAllowedConnectionAllowsNoRequest(t *testing.T) {
	t.Parallel()
	ca := gatewaytest.NewCA(t)
	seen := &counted{ca: ca}
	decider := gatewaytest.NewDecider(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: op.WillInspect}, nil
	})
	e := newEnv(t, gateway.WithDecider(decider), gateway.WithResolver(seen), gateway.WithCertificates(seen))
	resp, body := get(t, e.proxy.Client(t, "alice", ca.Pool()), e.server.URL("/x"))
	wantRefusal(t, resp, body, http.StatusForbidden, "denied")
	if c, l := seen.certificates.Load(), seen.lookup.Load(); c != 1 || l != 0 || e.up.count() != 0 {
		t.Errorf("%d certificates, %d lookups, %d requests", c, l, e.up.count())
	}
}
