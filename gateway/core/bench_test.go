package gateway_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/netpolicy"
)

func BenchmarkRequest(b *testing.B) {
	for name, secure := range map[string]bool{"plain": false, "inspected": true} {
		b.Run(name, func(b *testing.B) {
			upstream := gatewaytest.NewUpstream(b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "ok")
			}))
			ca := gatewaytest.NewCA(b)
			g, err := gateway.New(append(upstream.Options(),
				gateway.WithAuthenticator(gatewaytest.Authenticator{"alice": {ID: "alice"}}),
				gateway.WithDecider(gateway.DeciderFunc(
					func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
						return gateway.Verdict{Allow: true}, nil
					})),
				gateway.WithCertificates(ca),
			)...)
			if err != nil {
				b.Fatal(err)
			}
			client := gatewaytest.NewServer(b, g).Client(b, "alice", ca.Pool())
			url := upstream.PlainURL("/x")
			if secure {
				url = upstream.URL("/x")
			}
			for b.Loop() {
				req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, url, nil)
				if err != nil {
					b.Fatal(err)
				}
				resp, err := client.Do(req)
				if err != nil {
					b.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		})
	}
}

func BenchmarkRouteClassifier(b *testing.B) {
	c, err := gateway.NewRouteClassifier(routes)
	if err != nil {
		b.Fatal(err)
	}
	op := gateway.Operation{
		Protocol: gateway.ProtocolHTTP, Scheme: "https", Host: "api.example.com", Port: 443,
		Method: "POST", Path: "/repos/a/b/git/refs/heads/main",
	}
	for b.Loop() {
		if _, _, ok := c.Classify(op); !ok {
			b.Fatal("no match")
		}
	}
}

func BenchmarkTransparentForward(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	b.Cleanup(upstream.Close)
	g, err := gateway.New(
		gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
			func(context.Context, net.Conn) (gateway.Identity, error) { return gateway.Identity{ID: "bench"}, nil })),
		gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Passthrough: true})),
		gateway.WithTLSMode(gateway.TLSSelective),
		gateway.WithIPLiterals(),
		gateway.WithNetPolicy(netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}),
	)
	if err != nil {
		b.Fatal(err)
	}
	l, err := new(net.ListenConfig).Listen(b.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	address := netip.MustParseAddrPort(l.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- g.ServeTransparent(ctx, l, gateway.Transparent{
			Forwards: map[uint16]string{address.Port(): upstream.Listener.Addr().String()},
		})
	}()
	b.Cleanup(func() {
		cancel()
		if err := <-served; !errors.Is(err, context.Canceled) {
			b.Error(err)
		}
	})
	request := []byte("GET / HTTP/1.0\r\n\r\n")
	for b.Loop() {
		c, err := new(net.Dialer).DialContext(b.Context(), "tcp", address.String())
		if err != nil {
			b.Fatal(err)
		}
		if _, err := c.Write(request); err != nil {
			b.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, c); err != nil {
			b.Fatal(err)
		}
		_ = c.Close()
	}
}
