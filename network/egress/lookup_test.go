package egress_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func sameError(a, b error) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Error() == b.Error())
}

// Over random rules, Explain and ExplainResolve agree with Decide and Resolve,
// for requests, connections, tunnels and lookups. Two tls.mode demands are the
// one case where the decision is an error and the explanation a refusal.
func TestExplainAgreesOnRandomRules(t *testing.T) {
	t.Parallel()
	var tunnels, lookups, conflicts, ordered int
	randomSets(t, 2, 400, func(i int, rules, stop *egress.Rules) {
		for _, mode := range randomModes {
			options := []egress.Option{egress.WithTLSMode(mode)}
			if i%2 == 0 {
				options = append(options, egress.WithApprovals(manager(t)))
			}
			d, err := egress.New(serve(rules), serve(stop), options...)
			if err != nil {
				t.Fatal(err)
			}
			for _, op := range randomOps() {
				e, explainErr := d.Explain(t.Context(), op)
				v, err := d.Decide(t.Context(), op, true)
				v.Details = nil // the ID of a filed request
				if e.Conflict != "" {
					conflicts++
					if explainErr != nil || !errors.Is(err, egress.ErrIndeterminate) || v.Allow || e.Verdict.Allow ||
						e.Verdict.Code != egress.CodeTLSMode || !strings.Contains(err.Error(), egress.ObligationTLS) {
						t.Errorf("set %d, mode %s: conflict: Explain %+v, %v; Decide %+v, %v", i, mode, e.Verdict, explainErr, v, err)
					}
					continue
				}
				if !reflect.DeepEqual(e.Verdict, v) || !sameError(explainErr, err) {
					t.Errorf("set %d, mode %s, %+v: Explain %+v, %v; Decide %+v, %v", i, mode, op, e.Verdict, explainErr, v, err)
				}
				if (e.Blocker != nil) != (v.Code == egress.CodeTunnel) || (e.Tunnel != "") != (e.Blocker != nil) {
					t.Errorf("set %d, mode %s: %s with blocker %v, %q", i, mode, v.Code, e.Blocker, e.Tunnel)
				}
				if b := e.Blocker; b != nil {
					tunnels++
					if b.RuleOrder {
						ordered++
					}
					if b.String() != e.Tunnel || !named(e, *b) {
						t.Errorf("set %d, mode %s: blocker %+v is not among %+v", i, mode, *b, e.Rules())
					}
				}
			}
			for _, name := range []string{host, otherHost} {
				e, explainErr := d.ExplainResolve(t.Context(), identity(), name)
				got, err := d.Resolve(t.Context(), identity(), name)
				if e.Conflict != "" {
					conflicts++
					if explainErr != nil || !errors.Is(err, egress.ErrIndeterminate) || got.Allow || e.Resolution.Allow {
						t.Errorf("set %d: conflict of a lookup: %+v, %v; %+v, %v", i, e.Resolution, explainErr, got, err)
					}
					continue
				}
				if e.Resolution != got || !sameError(explainErr, err) || !reflect.DeepEqual(e.Verdict, gateway.Verdict{}) ||
					len(e.Evaluations) == 0 || e.Tunnel != "" {
					t.Errorf("set %d, %s: ExplainResolve %+v, %v; Resolve %+v, %v", i, name, e, explainErr, got, err)
				}
				if b := e.Blocker; b != nil {
					lookups++
					if got.Allow || len(b.Needs) == 0 || !named(e, *b) {
						t.Errorf("set %d, %s: blocker %+v, %+v", i, name, *b, got)
					}
				}
			}
		}
	})
	if tunnels < 20 || lookups < 20 || conflicts < 5 || ordered < 5 {
		t.Errorf("too few reached: %d tunnels, %d lookups, %d conflicts, %d by order", tunnels, lookups, conflicts, ordered)
	}
}

// named reports that the explanation evaluated the rule the blocker names.
func named(e egress.Explanation, b egress.Blocker) bool {
	return slices.ContainsFunc(e.Rules(), func(r egress.Rule) bool {
		return r.Document == b.Document && r.Layer == b.Layer && r.Policy == b.Policy && r.Rule == b.Rule &&
			(!b.Failed || r.State == policy.StateFailed)
	})
}

func TestExplainResolve(t *testing.T) {
	t.Parallel()
	const onName = `destination.host == "api.example.com"`
	cases := map[string]struct {
		rules *egress.Rules
		allow bool
		needs []string
		rule  string
	}{
		"allowed":     {rules: compile(t, grant(pol("p", allow("a", onName)))), allow: true},
		"tls is fine": {rules: compile(t, grant(pol("p", allow("a", onName, tlsMode(egress.TLSPassthrough))))), allow: true},
		"nothing":     {rules: compile(t, grant())},
		"denied":      {rules: compile(t, grant(pol("p", allow("a", onName))), guard("g", pol("q", deny("d", onName))))},
		"credential": {
			rules: compile(t, grant(pol("p", allow("a", onName, credentialUse("api/a"))))),
			needs: []string{egress.ObligationCredential}, rule: "a",
		},
		"approval": {
			rules: compile(t, grant(pol("p", rule("a", onName, policy.EffectRequireApproval, approvers("m"))))),
			needs: []string{"require_approval", egress.ObligationApproval}, rule: "a",
		},
		"limit": {
			rules: compile(t, grant(pol("p", allow("plain", onName), allow("a", onName, responseLimit(1))))),
			needs: []string{egress.ObligationResponseLimit}, rule: "a",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, err := decider(t, tc.rules).ExplainResolve(t.Context(), identity(), "API.Example.com.")
			if err != nil || e.Resolution.Allow != tc.allow {
				t.Fatalf("%+v, %v", e.Resolution, err)
			}
			if tc.needs == nil {
				if e.Blocker != nil {
					t.Errorf("blocker %+v", e.Blocker)
				}
				return
			}
			want := &egress.Blocker{Document: egress.DocumentRules, Layer: "grants", Policy: "p", Rule: tc.rule, Needs: tc.needs}
			if !reflect.DeepEqual(e.Blocker, want) || !strings.Contains(e.Blocker.String(), tc.needs[0]) {
				t.Errorf("blocker %+v", e.Blocker)
			}
		})
	}
}

func TestExplainResolveEmergencyAndErrors(t *testing.T) {
	t.Parallel()
	d, err := egress.New(
		serve(compile(t, grant(pol("p", allow("a", ""))))),
		serve(emergency(t, pol("stop", rule("ask", "", policy.EffectRequireApproval, approvers("m"))))),
	)
	if err != nil {
		t.Fatal(err)
	}
	e, err := d.ExplainResolve(t.Context(), identity(), host)
	if err != nil || e.Blocker == nil || e.Blocker.Document != egress.DocumentEmergency ||
		!strings.Contains(e.Blocker.String(), "of the emergency document") {
		t.Errorf("%+v, %v", e.Blocker, err)
	}
	if _, err := d.ExplainResolve(t.Context(), identity(), "not a name"); !errors.Is(err, egress.ErrUnsupported) {
		t.Errorf("name: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.ExplainResolve(ctx, identity(), host); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

// Demands of the two documents conflict only where they meet, and are a refusal
// in an explanation too.
func TestExplainConflictAcrossDocuments(t *testing.T) {
	t.Parallel()
	d, err := egress.New(
		serve(compile(t, grant(pol("p", allow("a", "", tlsMode(egress.TLSPassthrough)))))),
		serve(emergency(t, pol("stop", allow("look", "", tlsMode(egress.TLSInspect))))),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []gateway.Operation{connectOp(host), requestOp("GET", "/")} {
		e, err := d.Explain(t.Context(), op)
		if err != nil || e.Conflict == "" || e.Verdict.Code != egress.CodeTLSMode || e.Verdict.Reason != e.Conflict ||
			e.Verdict.Revision == "" || len(e.Rules()) < 2 {
			t.Errorf("%s: %+v, %+v, %v", op.Protocol, e.Verdict, e.Rules(), err)
		}
		if _, err := d.Decide(t.Context(), op, true); !errors.Is(err, egress.ErrIndeterminate) {
			t.Errorf("Decide: %v", err)
		}
	}
	e, err := d.ExplainResolve(t.Context(), identity(), host)
	if err != nil || e.Conflict == "" || e.Resolution.Allow {
		t.Errorf("lookup: %+v, %v", e.Resolution, err)
	}
}

// The order of conditions is blamed only where another order would help.
func TestBlockerRuleOrder(t *testing.T) {
	t.Parallel()
	const get = `action == "http.request" && request.method == "GET"`
	const here, there = `destination.host == "api.example.com"`, `destination.host == "other.example.com"`
	for name, tc := range map[string]struct {
		when    string
		ordered bool
	}{
		"request before another host": {get + " && " + there, true},
		"with and":                    {get + " and " + there, true},
		"nested chain":                {"(" + get + " && destination.port == 443) && " + there, true},
		"a function":                  {get + ` && hostMatches("*.example.org", destination.host)`, true},
		"a parameter":                 {get + " && destination.host == params.other", true},
		"the host it is for":          {get + " && " + here, false},
		"request alone":               {get, false},
		"an or":                       {"(" + get + " && " + there + ") || destination.port == 443", false},
		"later reads the request":     {get + ` && request.path == "/"`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := pol("p", allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough)), allow("r", tc.when))
			p.Params = map[string]any{"other": "other.example.com"}
			d := decider(t, compile(t, grant(p)), egress.WithTLSMode(gateway.TLSSelective))
			e, err := d.Explain(t.Context(), connectOp(host))
			if err != nil || e.Blocker == nil || e.Blocker.Rule != "r" || e.Blocker.RuleOrder != tc.ordered ||
				strings.Contains(e.Tunnel, "left to right") != tc.ordered {
				t.Errorf("%+v, %q, %v", e.Blocker, e.Tunnel, err)
			}
		})
	}
}

// The order the message asks for lets the tunnel through.
func TestBlockerRuleOrderPutRight(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("p",
		allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough)),
		allow("r", `action == "http.request" && destination.host == "other.example.com" && request.method == "GET"`),
	))), egress.WithTLSMode(gateway.TLSSelective))
	e, err := d.Explain(t.Context(), connectOp(host))
	if err != nil || e.Blocker != nil || !e.Verdict.Passthrough {
		t.Errorf("%+v, %+v, %v", e.Verdict, e.Blocker, err)
	}
}

func TestBlockerString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		b    egress.Blocker
		want string
	}{
		{egress.Blocker{Failed: true}, "the rules cannot be evaluated without the request"},
		{egress.Blocker{Layer: "l", Policy: "p"}, `the default of policy "p" in layer "l" applies to this host and has to see the request`},
		{egress.Blocker{Layer: "l", Policy: "p", Rule: "r", Failed: true}, `rule "r" of policy "p" in layer "l" cannot be evaluated without the request`},
	} {
		if got := tc.b.String(); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
}
