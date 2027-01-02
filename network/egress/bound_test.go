package egress_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

// approvalRules needs an approval, for two uses, of every request to the host.
func approvalRules(tb testing.TB, obligations ...policy.Obligation) *egress.Rules {
	tb.Helper()
	return compile(tb, grant(pol("p", rule("w", toHost, policy.EffectRequireApproval,
		append(obligations, approvers("maintainers", "uses", 2))...))))
}

// An approval is for the response transforms and the response limit it was
// filed under, and shows them.
func TestApprovalBindsTheResponse(t *testing.T) {
	t.Parallel()
	csp := func(value string) policy.Obligation {
		return headers(egress.ObligationResponseHeaders, map[string]any{"Content-Security-Policy": value}, "Server")
	}
	for name, changed := range map[string][]policy.Obligation{
		"headers removed": {responseLimit(10)},
		"header changed":  {csp("default-src *"), responseLimit(10)},
		"limit removed":   {csp("default-src 'none'")},
		"limit changed":   {csp("default-src 'none'"), responseLimit(11)},
		"both removed":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := manager(t)
			src := serve(approvalRules(t, csp("default-src 'none'"), responseLimit(10)))
			d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
			if err != nil {
				t.Fatal(err)
			}
			op := requestOp("POST", "/items")
			id := pending(t, d, op)
			filed, err := m.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal([]any{filed.Operation.Parameters["response_headers"], filed.Operation.Parameters["response_limit"]})
			if want := `[{"remove":["Server"],"set":{"Content-Security-Policy":"default-src 'none'"}},10]`; err != nil || string(got) != want {
				t.Errorf("the approver sees %s, %v", got, err)
			}
			approve(t, m, id, "maria")
			if v := decide(t, d, op, true); !v.Allow {
				t.Fatalf("approved: %+v", v)
			}
			running := op
			running.BodyDigest = nil
			if v := decide(t, d, running, false); !v.Allow {
				t.Fatalf("unchanged: %+v", v)
			}
			src.set(approvalRules(t, changed...), nil)
			if v := decide(t, d, running, false); v.Allow {
				t.Errorf("the open flow goes on: %+v", v)
			}
			next := op
			next.FlowID = "flw_2"
			if v := decide(t, d, next, true); v.Allow || v.Details[egress.DetailApprovalID] == id {
				t.Errorf("the use left is spent on another response: %+v", v)
			}
		})
	}
}

// Without transforms and limits the parameters are those of 0.2.0, and removed
// request headers are among them when there are any.
func TestApprovalParameters(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		obligations []policy.Obligation
		want        string
	}{
		"none": {nil, `[null,null,null]`},
		"request removal": {
			[]policy.Obligation{headers(egress.ObligationRequestHeaders, nil, "X-Debug")},
			`[{"remove":["X-Debug"],"set":null},null,null]`,
		},
		"response limit of 0": {[]policy.Obligation{responseLimit(0)}, `[null,null,0]`},
	} {
		m := manager(t)
		d := decider(t, approvalRules(t, c.obligations...), egress.WithApprovals(m))
		filed, err := m.Get(t.Context(), pending(t, d, requestOp("POST", "/items")))
		if err != nil {
			t.Fatal(err)
		}
		p := filed.Operation.Parameters
		got, err := json.Marshal([]any{p["request_headers"], p["response_headers"], p["response_limit"]})
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %s, %v", name, got, err)
		}
	}
}

// The permission a requirement records covers the response too, also where a
// request header transform stays.
func TestApprovalPermissionOfTheResponse(t *testing.T) {
	t.Parallel()
	request := headers(egress.ObligationRequestHeaders, map[string]any{"X-A": "1"})
	response := func(value string) policy.Obligation {
		return headers(egress.ObligationResponseHeaders, map[string]any{"X-B": value})
	}
	seen := map[string]string{}
	for name, obligations := range map[string][]policy.Obligation{
		"base":   {request, response("1"), responseLimit(10)},
		"header": {request, response("2"), responseLimit(10)},
		"limit":  {request, response("1"), responseLimit(11)},
	} {
		m := manager(t)
		d := decider(t, approvalRules(t, obligations...), egress.WithApprovals(m))
		filed, err := m.Get(t.Context(), pending(t, d, requestOp("POST", "/items")))
		if err != nil {
			t.Fatal(err)
		}
		if other, ok := seen[filed.Requirement.Permission]; ok {
			t.Errorf("%s and %s have one permission", name, other)
		}
		seen[filed.Requirement.Permission] = name
	}
}

// limit.body is not part of an approval: the body it covers is the same
// whatever the limit, and no other one gets through.
func TestApprovalAndBodyLimitChange(t *testing.T) {
	t.Parallel()
	m := manager(t)
	limit := obligation(egress.ObligationBodyLimit, map[string]any{"max": 5})
	src := serve(approvalRules(t, limit))
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
	if err != nil {
		t.Fatal(err)
	}
	op := withBody(requestOp("POST", "/items"), "abc")
	id := pending(t, d, op)
	approve(t, m, id, "maria")
	src.set(approvalRules(t), nil)
	if v := decide(t, d, withBody(requestOp("POST", "/items"), "abcdefgh"), true); v.Allow {
		t.Errorf("another body: %+v", v)
	}
	if v := decide(t, d, op, true); !v.Allow {
		t.Errorf("the approved body: %+v", v)
	}
}

// What gateway/core does not carry out on an endpoint is refused before an
// approval is filed or spent.
func TestEndpointTransformThatCannotRun(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]policy.Obligation{
		"location removed":     headers(egress.ObligationResponseHeaders, nil, "Location"),
		"content location set": headers(egress.ObligationResponseHeaders, map[string]any{"content_location": "/a"}),
		"refresh removed":      headers(egress.ObligationResponseHeaders, nil, "Refresh"),
	} {
		m := &counting{Manager: manager(t)}
		d := decider(t, approvalRules(t, o), egress.WithApprovals(m))
		v := decide(t, d, endpointOp("models", "GET", "/v1"), true)
		if v.Allow || v.Code != egress.CodeTransform {
			t.Errorf("%s: %+v", name, v)
		}
		if m.requests.Load() != 0 || m.consumes.Load() != 0 {
			t.Errorf("%s: the approval manager was asked", name)
		}
		// Elsewhere the gateway carries it out.
		if v := decide(t, d, requestOp("GET", "/v1"), true); v.Code != egress.CodeApprovalRequired {
			t.Errorf("%s through the proxy: %+v", name, v)
		}
	}
	// The same names on the request are no matter of the endpoint.
	d := decider(t, compile(t, grant(pol("p", allow("a", toHost,
		headers(egress.ObligationRequestHeaders, nil, "Refresh"))))))
	if v := decide(t, d, endpointOp("models", "GET", "/v1"), true); !v.Allow {
		t.Errorf("request header: %+v", v)
	}
}

func TestNilPointerSources(t *testing.T) {
	t.Parallel()
	var none *live.Value[*egress.Rules]
	good := serve(compile(t, grant()))
	stop := serve(emergency(t))
	for name, pair := range map[string][2]egress.Source{
		"rules":          {none, stop},
		"emergency":      {good, none},
		"aged rules":     {egress.Aged(none, live.DefaultMaxAge), stop},
		"aged emergency": {good, egress.Aged(none, live.DefaultMaxAge)},
	} {
		if _, err := egress.New(pair[0], pair[1]); !errors.Is(err, egress.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d, err := egress.New(good, stop, egress.WithDomains(func(gateway.Identity) (egress.Source, error) { return none, nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Decide(t.Context(), requestOp("GET", "/"), true); !errors.Is(err, egress.ErrPolicyUnavailable) {
		t.Errorf("Decide: %v", err)
	}
	if res, err := d.Resolve(t.Context(), identity(), host); !errors.Is(err, egress.ErrPolicyUnavailable) || res.Allow {
		t.Errorf("Resolve: %+v, %v", res, err)
	}
}

// An IPv4 address written as IPv6 is refused by both, as gateway.HostList does.
func TestMappedException(t *testing.T) {
	t.Parallel()
	for _, h := range []string{"::ffff:192.0.2.9", "::ffff:c000:209"} {
		s := egress.InspectionSettings{
			Mode: egress.InspectionRequired, Exceptions: []egress.Exception{{Host: h, Port: 443}},
		}
		_, policyErr := egress.InspectionPolicy("p", s)
		_, listErr := egress.TunnelExceptions(s)
		if !slices.Equal([]bool{errors.Is(policyErr, egress.ErrInvalidOption), errors.Is(listErr, egress.ErrInvalidOption)}, []bool{true, true}) {
			t.Errorf("%s: %v, %v", h, policyErr, listErr)
		}
	}
}
