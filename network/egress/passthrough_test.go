package egress_test

import (
	"errors"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func TestPassthroughRefusedWhenARuleNeedsToSee(t *testing.T) {
	t.Parallel()
	const (
		here   = `destination.host == "api.example.com"`
		asHTTP = `action == "http.request" && ` + here
	)
	tunnel := grant(pol("tunnel", allow("tunnel", `action == "network.connect" && `+here, tlsMode(egress.TLSPassthrough))))
	with := func(rules ...policy.Rule) []policy.Layer {
		l := grant(tunnel.Policies[0], pol("more", rules...))
		return []policy.Layer{l}
	}
	guarded := func(rules ...policy.Rule) []policy.Layer {
		return []policy.Layer{tunnel, guard("parent", pol("parent", rules...))}
	}
	tests := []struct {
		name   string
		layers []policy.Layer
		code   string // "" tunnels
	}{
		{"nothing else", with(), ""},
		{"a rule that reads the method", with(allow("r", asHTTP+` && request.method == "GET"`)), egress.CodeTunnel},
		{"a rule that reads the path", with(deny("r", asHTTP+` && request.path startsWith "/admin"`)), egress.CodeTunnel},
		{"a guard that reads the method", guarded(deny("r", asHTTP+` && request.method == "DELETE"`)), egress.CodeTunnel},
		{"a rule that reads the resource", with(allow("r", asHTTP+` && request.resource.repo == "x"`)), egress.CodeTunnel},
		{"a rule that reads the name", with(allow("r", asHTTP+` && request.name == ""`)), egress.CodeTunnel},
		{"a credential", with(allow("r", asHTTP, credentialUse("api/token"))), egress.CodeTunnel},
		{"a credential on the connection", with(allow("r", here, credentialUse("api/token"))), egress.CodeTunnel},
		{"an approval", with(allow("r", asHTTP, approvers("maintainers"))), egress.CodeTunnel},
		{"an approval effect", with(rule("r", asHTTP, policy.EffectRequireApproval)), egress.CodeTunnel},
		{"an approval only a guard asks", guarded(rule("r", asHTTP, policy.EffectRequireApproval)), egress.CodeTunnel},
		{"a body limit", with(allow("r", asHTTP, obligation(egress.ObligationBodyLimit, map[string]any{"max": 10}))), egress.CodeTunnel},
		{"an audit demand", guarded(allow("r", asHTTP, obligation(egress.ObligationAudit, nil))), egress.CodeTunnel},
		{"a deny rule", with(deny("r", asHTTP)), egress.CodeTunnel},
		{"a demand to inspect requests", with(allow("r", asHTTP, tlsMode(egress.TLSInspect))), egress.CodeTunnel},
		{"a guard's demand to inspect requests", guarded(allow("r", asHTTP, tlsMode(egress.TLSInspect))), egress.CodeTunnel},
		{"a guard's default deny", []policy.Layer{tunnel, guard("parent", policy.Policy{
			ID: "parent", Rules: []policy.Rule{allow("connect", `action == "network.connect"`)},
			Default: &policy.RuleResult{Effect: policy.EffectDeny},
		})}, egress.CodeTunnel},
		{"a failure that allow_overrides hides", []policy.Layer{grant(tunnel.Policies[0], policy.Policy{
			ID: "lenient", Strategy: policy.AllowOverrides, Rules: []policy.Rule{
				allow("get", asHTTP+` && request.method == "GET"`, credentialUse("api/token")),
				allow("all", here),
			},
		})}, egress.CodeTunnel},

		// What does not concern this host, or cannot matter in a tunnel.
		{"the method of another host", with(allow("r", `action == "http.request" && destination.host == "other.example.com" && request.method == "GET"`)), ""},
		{"a credential of another host", with(allow("r", `destination.host == "other.example.com"`, credentialUse("api/token"))), ""},
		{"a credential of another identity", with(allow("r", asHTTP+` && subject.id == "other"`, credentialUse("api/token"))), ""},
		{"a demand for passthrough on requests", with(allow("r", asHTTP, tlsMode(egress.TLSPassthrough))), ""},
		{"a grant that denies the rest by default", []policy.Layer{grant(policy.Policy{
			ID: "tunnel", Rules: tunnel.Policies[0].Rules, Default: &policy.RuleResult{Effect: policy.EffectDeny},
		})}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := decider(t, compile(t, tt.layers...), egress.WithTLSMode(gateway.TLSSelective))
			v := decide(t, d, connectOp(host), true)
			if tt.code == "" {
				if !v.Allow || !v.Passthrough || v.Credential != "" || v.MaxBody != 0 {
					t.Fatalf("got %+v, want a tunnel", v)
				}
				return
			}
			if v.Allow || v.Passthrough || v.Code != tt.code {
				t.Fatalf("got %+v, want a refusal with %s", v, tt.code)
			}
		})
	}
}

// A grant that fails on the connection leaves it undecided where it could be
// tunneled, and does not where it is inspected anyway.
func TestGrantThatFailsOnTheConnection(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("p",
		allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough)),
		allow("read", `destination.host == "api.example.com" && request.method == "GET"`),
	))))
	op := connectOp(host)
	if v, err := d.Decide(t.Context(), op, true); !errors.Is(err, egress.ErrIndeterminate) || v.Allow {
		t.Errorf("could be tunneled: %+v, %v", v, err)
	}
	// The grant's demand is unknown, and the gateway inspects whatever it is.
	op.WillInspect = true
	if v := decide(t, d, op, true); !v.Allow || v.Passthrough {
		t.Errorf("inspected: %+v", v)
	}
}

func TestOptionalReadsOfRequestAreRefused(t *testing.T) {
	t.Parallel()
	refused := []string{
		`(request?.method ?? "") == ""`,
		`(request ?? nil) == nil`,
		`(request?.method) == nil`,
		`(request?.resource?.x ?? "") == ""`,
		`(request.method ?? "GET") == "GET"`,
		`(request?.resource ?? request?.resource) == nil`,
		`any([1], (request?.method ?? "") == "")`,
	}
	for _, when := range refused {
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", allow("r", when)))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s: got %v, want ErrInvalidRules", when, err)
		}
		_, err = egress.CompileEmergency(t.Context(), []policy.Policy{pol("p", deny("r", when))})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("emergency %s: got %v, want ErrInvalidRules", when, err)
		}
	}
	compile(t, grant(pol("p", allow("r", `(subject.attributes?.team ?? "") == "build"`))))
}
