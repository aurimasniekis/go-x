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
