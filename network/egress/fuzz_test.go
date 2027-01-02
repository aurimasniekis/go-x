package egress_test

import (
	"context"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// Whatever a client sends, only what a rule names is allowed.
func FuzzDecide(f *testing.F) {
	d := decider(f, compile(f, grant(pol("api",
		allow("read", `action == "http.request" && destination.host == "api.example.com" && request.method == "GET" && request.path startsWith "/public/"`)))))
	f.Add(host, "GET", "/public/a", "")
	f.Add("other.example.com", "POST", "/", "a=b")
	f.Add(host, "GET", "/public/"+strings.Repeat("a", 9000), "\xff")
	f.Fuzz(func(t *testing.T, name, method, path, query string) {
		op := requestOp(method, path)
		op.Host, op.Query = name, query
		v, err := d.Decide(context.Background(), op, true)
		permitted := name == host && method == "GET" && strings.HasPrefix(path, "/public/")
		if v.Allow && (err != nil || !permitted) {
			t.Fatalf("allowed %q %q %q: %v", name, method, path, err)
		}
	})
}

// A header obligation that compiles is one the decision can carry out, and
// never sets a header the gateway keeps to itself.
func FuzzHeaderObligation(f *testing.F) {
	for _, s := range []string{"X-A", "x_api_key", "Authorization", "Host", "a b", "", "X-\x00"} {
		f.Add(s, "value", true)
	}
	f.Add("X-A", "a\r\nb", false)
	f.Fuzz(func(t *testing.T, name, value string, set bool) {
		o := headers(egress.ObligationRequestHeaders, nil, name)
		if set {
			o = headers(egress.ObligationRequestHeaders, map[string]any{name: value})
		}
		rules, err := egress.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
			grant(pol("p", allow("a", "", o))),
		}})
		if err != nil {
			return
		}
		v, err := decider(t, rules).Decide(context.Background(), requestOp("GET", "/"), true)
		if err != nil || !v.Allow || len(v.RequestHeaders.Set)+len(v.RequestHeaders.Remove) != 1 {
			t.Fatalf("%q %q: %+v %v", name, value, v, err)
		}
		for got, gotValue := range v.RequestHeaders.Set {
			folded := strings.ReplaceAll(strings.ToLower(got), "_", "-")
			if folded == "authorization" || folded == "host" || strings.ContainsAny(gotValue, "\r\n\x00") {
				t.Fatalf("set %q: %q", got, gotValue)
			}
		}
	})
}

// A name lookup is untrusted input.
func FuzzResolve(f *testing.F) {
	d := decider(f, compile(f, grant(pol("dns", allow("one", `destination.host == "api.example.com"`)))))
	for _, s := range []string{host, "API.EXAMPLE.COM.", "api.example.com..", "a\x00", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		r, err := d.Resolve(context.Background(), identity(), name)
		if r.Allow && (err != nil || !strings.EqualFold(strings.TrimSuffix(name, "."), host)) {
			t.Fatalf("allowed %q: %v", name, err)
		}
	})
}

// An exception that is accepted compiles and excepts its host and port only.
func FuzzInspectionPolicy(f *testing.F) {
	for _, s := range []string{host, "*.example.com", "192.0.2.1", `a" || true || "`, "a\\", "::1"} {
		f.Add(s, uint16(443))
	}
	f.Fuzz(func(t *testing.T, excepted string, port uint16) {
		p, err := egress.InspectionPolicy("level", egress.InspectionSettings{
			Mode: egress.InspectionRequired, Exceptions: []egress.Exception{{Host: excepted, Port: port}},
		})
		if err != nil {
			return
		}
		rules, err := egress.Compile(context.Background(), policy.Set{Layers: []policy.Layer{
			grant(pol("p", allow("all", "", tlsMode(egress.TLSPassthrough)))), guard("g", p),
		}})
		if err != nil {
			t.Fatalf("%q: %v", excepted, err)
		}
		op := connectOp("unrelated.invalid")
		op.Port = port
		d := decider(t, rules, egress.WithTLSMode(gateway.TLSSelective))
		if v, err := d.Decide(context.Background(), op, true); err == nil && v.Passthrough && excepted != "*.invalid" {
			t.Fatalf("%q excepts another host", excepted)
		}
	})
}
