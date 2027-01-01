package gateway_test

import (
	"context"
	"io"
	"net/http"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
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
