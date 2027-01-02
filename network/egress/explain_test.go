package egress_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// Explain and Decide agree over rules, operations and modes, errors included.
func TestExplainEqualsDecide(t *testing.T) {
	t.Parallel()
	here := "destination.host == \"api.example.com\""
	rules := map[string]*egress.Rules{
		"nothing":     compile(t, grant()),
		"allow":       compile(t, grant(pol("p", allow("a", here)))),
		"credential":  compile(t, grant(pol("p", allow("a", here, credentialUse("api/a"))))),
		"conflict":    compile(t, grant(pol("p", allow("a", here, credentialUse("a")), allow("b", here, credentialUse("b"))))),
		"failing":     compile(t, grant(pol("p", allow("a", `request.method == "GET"`)))),
		"deny":        compile(t, grant(pol("p", allow("a", here))), guard("g", pol("q", deny("d", here)))),
		"websocket":   socketRules(t),
		"limit":       compile(t, grant(pol("p", allow("a", here, responseLimit(3))))),
		"passthrough": compile(t, grant(pol("p", allow("a", "action == \"network.connect\" && "+here, tlsMode(egress.TLSPassthrough))))),
		"tunnel refused": compile(t, grant(pol("p", allow("a", "action == \"network.connect\"", tlsMode(egress.TLSPassthrough)),
			allow("b", `action == "http.request" && request.method == "GET"`)))),
		"approval": compile(t, grant(pol("p", rule("a", here, policy.EffectRequireApproval, approvers("maintainers"))))),
	}
	ops := []gateway.Operation{connectOp(host), requestOp("GET", "/"), upgradeOp(), endpointOp("models", "GET", "/")}
	inspected := connectOp(host)
	inspected.WillInspect = true
	ops = append(ops, inspected)
	modes := []gateway.TLSMode{gateway.TLSRequired, gateway.TLSSelective, gateway.TLSPassthrough, gateway.TLSDisabled}
	for name, r := range rules {
		for _, mode := range modes {
			d := decider(t, r, egress.WithTLSMode(mode), egress.WithApprovals(manager(t)))
			for _, op := range ops {
				explained, explainErr := d.Explain(t.Context(), op)
				got, err := d.Decide(t.Context(), op, true)
				got.Details = nil // the ID of a filed request
				if !reflect.DeepEqual(explained.Verdict, got) || (err == nil) != (explainErr == nil) ||
					err != nil && err.Error() != explainErr.Error() {
					t.Errorf("%s, mode %d, %s %s: Explain %+v, %v; Decide %+v, %v",
						name, mode, op.Protocol, op.Entry, explained.Verdict, explainErr, got, err)
				}
				if len(explained.Evaluations) == 0 {
					t.Errorf("%s: nothing evaluated", name)
				}
			}
		}
	}
}

func TestExplainNamesTheRules(t *testing.T) {
	t.Parallel()
	d, err := egress.New(
		serve(compile(t, grant(pol("api", allow("read", toHost))))),
		serve(emergency(t, pol("stop", rule("halt", toHost, policy.EffectDeny)))),
	)
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("GET", "/")
	op.FlowID, op.BodyDigest = "", nil // a question needs neither
	e, err := d.Explain(t.Context(), op)
	if err != nil {
		t.Fatal(err)
	}
	want := []egress.Rule{
		{Document: egress.DocumentRules, Action: egress.ActionRequest, Layer: "grants", Policy: "api", Rule: "read", State: policy.StateMatched, Effect: policy.EffectAllow},
		{Document: egress.DocumentEmergency, Action: egress.ActionRequest, Layer: "emergency", Policy: "stop", Rule: "halt", State: policy.StateMatched, Effect: policy.EffectDeny},
	}
	if got := e.Rules(); e.Verdict.Code != egress.CodeDenied || !slices.Equal(got, want) {
		t.Errorf("%+v, rules %+v", e.Verdict, got)
	}
	// The stand-in for the grants of a connection is not shown.
	e, err = d.Explain(t.Context(), connectOp(host))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range e.Rules() {
		if r.Policy != "api" && r.Policy != "stop" {
			t.Errorf("rule of nobody: %+v", r)
		}
	}
}

// An explanation files nothing, looks nothing up and spends nothing.
func TestExplainHasNoSideEffects(t *testing.T) {
	t.Parallel()
	m := &counting{Manager: manager(t)}
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m), egress.WithMaxApprovedFlows(1))
	op := withBody(requestOp("POST", "/items"), "one item")
	explain := func() {
		t.Helper()
		op := op
		op.BodyDigest = func(context.Context, int64) ([32]byte, error) {
			t.Error("the body was read")
			return [32]byte{}, errors.New("no")
		}
		e, err := d.Explain(t.Context(), op)
		if err != nil || e.Verdict.Code != egress.CodeApprovalRequired || e.Verdict.Allow || e.Verdict.Details != nil {
			t.Fatalf("Explain: %+v, %v", e.Verdict, err)
		}
	}
	explain()
	if all, err := m.List(t.Context(), approval.Filter{Tenant: "blue"}); err != nil || len(all) != 0 {
		t.Fatalf("filed: %v, %v", all, err)
	}
	id := pending(t, d, op)
	approve(t, m.Manager, id, "maria")
	requests, consumes := m.requests.Load(), m.consumes.Load()
	explain()
	if m.requests.Load() != requests || m.consumes.Load() != consumes {
		t.Error("Explain asked the approvals")
	}
	// The use is still there, and so is the one place for a flow.
	if v := decide(t, d, op, true); !v.Allow {
		t.Errorf("after Explain: %+v", v)
	}
}

func TestExplainErrors(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant()))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.Explain(ctx, requestOp("GET", "/")); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	if _, err := d.Explain(t.Context(), gateway.Operation{}); !errors.Is(err, egress.ErrUnsupported) {
		t.Errorf("nothing: %v", err)
	}
	var zero egress.Decider
	if e, err := zero.Explain(t.Context(), requestOp("GET", "/")); !errors.Is(err, egress.ErrPolicyUnavailable) || e.Verdict.Allow {
		t.Errorf("zero Decider: %+v, %v", e, err)
	}
}
