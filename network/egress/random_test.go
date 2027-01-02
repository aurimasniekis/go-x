package egress_test

import (
	"context"
	"math/rand/v2"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

const otherHost = "other.example.com"

// randomConditions reach the host, the port, the action and the request in
// several orders, so that rules fail, apply and do not match.
var randomConditions = []string{
	"",
	`destination.host == "api.example.com"`,
	`destination.host == "other.example.com"`,
	`destination.host != "api.example.com"`,
	`destination.port == 443`,
	`action == "network.connect"`,
	`action == "http.request"`,
	`action == "dns.resolve" && destination.host == "api.example.com"`,
	`action == "network.connect" && destination.host == "api.example.com"`,
	`request.method == "GET"`,
	`request.method == "GET" && destination.host == "api.example.com"`,
	`destination.host == "api.example.com" && request.method == "GET"`,
	`request.path startsWith "/a" && destination.host == "other.example.com"`,
	`action == "http.request" && request.method == "POST"`,
	`action == "http.request" && request.method == "GET" && destination.host == "other.example.com"`,
	`(request.method == "GET" && destination.host == "other.example.com") || destination.port == 80`,
}

func randomObligations(r *rand.Rand) []policy.Obligation {
	all := []policy.Obligation{
		tlsMode(egress.TLSInspect), tlsMode(egress.TLSPassthrough), tlsMode(egress.TLSPassthrough),
		credentialUse("api/a"), credentialUse("api/b"),
		obligation(egress.ObligationBodyLimit, map[string]any{"max": 10}),
		responseLimit(10),
		obligation(egress.ObligationRequestHeaders, map[string]any{"set": map[string]any{"X-A": "1"}}),
		obligation(egress.ObligationWebSocket, nil),
		obligation(egress.ObligationAudit, nil),
	}
	var out []policy.Obligation
	for r.IntN(3) == 0 {
		out = append(out, all[r.IntN(len(all))])
	}
	return out
}

func randomRules(r *rand.Rand, prefix string, most int) []policy.Rule {
	var out []policy.Rule
	for i := range 1 + r.IntN(most) {
		id := prefix + string(rune('a'+i))
		when := randomConditions[r.IntN(len(randomConditions))]
		switch r.IntN(8) {
		case 0:
			out = append(out, deny(id, when))
		case 1:
			out = append(out, rule(id, when, policy.EffectRequireApproval,
				append(randomObligations(r), approvers("maintainers"))...))
		default:
			out = append(out, allow(id, when, randomObligations(r)...))
		}
	}
	return out
}

// randomSet returns the rules and the emergency document of one draw, or false
// for a draw that does not compile.
func randomSet(r *rand.Rand) (rules, stop *egress.Rules, ok bool) {
	layers := []policy.Layer{grant(pol("one", randomRules(r, "one-", 3)...))}
	if r.IntN(2) == 0 {
		layers[0].Policies = append(layers[0].Policies, pol("two", randomRules(r, "two-", 2)...))
	}
	if r.IntN(3) == 0 {
		layers = append(layers, guard("parent", pol("parent", randomRules(r, "parent-", 2)...)))
	}
	var emergencies []policy.Policy
	if r.IntN(5) == 0 {
		emergencies = append(emergencies, pol("stop", randomRules(r, "stop-", 1)...))
	}
	rules, err := egress.Compile(context.Background(), policy.Set{Layers: layers})
	if err != nil {
		return nil, nil, false
	}
	stop, err = egress.CompileEmergency(context.Background(), emergencies)
	if err != nil {
		return nil, nil, false
	}
	return rules, stop, true
}

// randomSets calls use with n sets that compile, always the same for a seed.
func randomSets(tb testing.TB, seed uint64, n int, use func(i int, rules, stop *egress.Rules)) {
	tb.Helper()
	r := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // reproducible test cases
	for i, draws := 0, 0; i < n; draws++ {
		if draws > 20*n {
			tb.Fatal("too few of the drawn sets compile")
		}
		if rules, stop, ok := randomSet(r); ok {
			use(i, rules, stop)
			i++
		}
	}
}

var randomModes = []gateway.TLSMode{gateway.TLSRequired, gateway.TLSSelective, gateway.TLSPassthrough, gateway.TLSDisabled}

// randomOps are connections, with and without WillInspect, and requests.
func randomOps() []gateway.Operation {
	var out []gateway.Operation
	for _, name := range []string{host, otherHost} {
		for _, inspect := range []bool{false, true} {
			op := connectOp(name)
			op.WillInspect = inspect
			out = append(out, op)
		}
		for _, method := range []string{"GET", "POST"} {
			op := requestOp(method, "/a")
			op.Host = name
			out = append(out, op)
		}
	}
	return append(out, upgradeOp())
}
