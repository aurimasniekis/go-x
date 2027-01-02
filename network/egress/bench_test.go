package egress_test

import (
	"context"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
)

func BenchmarkDecide(b *testing.B) {
	rules := compile(b,
		grant(pol("api",
			allow("read", `action == "http.request" && destination.host == "api.example.com" && request.method == "GET"`),
			allow("tunnel", `action == "network.connect" && destination.host == "pinned.example.com"`, tlsMode(egress.TLSPassthrough)),
		)),
		guard("parent", pol("parent", deny("no", `destination.host == "bad.example.com"`))),
	)
	d := decider(b, rules, egress.WithTLSMode(gateway.TLSSelective))
	request, inspect, tunnel := requestOp("GET", "/a"), connectOp(host), connectOp("pinned.example.com")
	for name, op := range map[string]*gateway.Operation{"request": &request, "inspect": &inspect, "tunnel": &tunnel} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if v, err := d.Decide(context.Background(), *op, true); err != nil || !v.Allow {
					b.Fatal(v, err)
				}
			}
		})
	}
}

func BenchmarkExplain(b *testing.B) {
	d := decider(b, compile(b, grant(pol("api", allow("read", toAPI,
		headers(egress.ObligationRequestHeaders, map[string]any{"X-A": "1"}, "X-B"), responseLimit(1024))))))
	op := requestOp("GET", "/a")
	b.ReportAllocs()
	for b.Loop() {
		if e, err := d.Explain(context.Background(), op); err != nil || !e.Verdict.Allow {
			b.Fatal(e.Verdict, err)
		}
	}
}
