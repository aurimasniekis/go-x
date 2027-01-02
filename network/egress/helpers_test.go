package egress_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"sync"
	"testing"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

const host = "api.example.com"

// rule is a rule with an effect and obligations.
func rule(id, when string, effect policy.Effect, obligations ...policy.Obligation) policy.Rule {
	return policy.Rule{ID: id, When: when, Result: policy.RuleResult{Effect: effect, Obligations: obligations}}
}

func allow(id, when string, obligations ...policy.Obligation) policy.Rule {
	return rule(id, when, policy.EffectAllow, obligations...)
}

func deny(id, when string) policy.Rule { return rule(id, when, policy.EffectDeny) }

func obligation(kind string, parameters map[string]any) policy.Obligation {
	return policy.Obligation{Type: kind, Parameters: parameters}
}

func tlsMode(mode string) policy.Obligation {
	return obligation(egress.ObligationTLS, map[string]any{"mode": mode})
}

func credentialUse(ref string) policy.Obligation {
	return obligation(egress.ObligationCredential, map[string]any{"reference": ref})
}

func approvers(name string, extra ...any) policy.Obligation {
	p := map[string]any{"approvers": name}
	for i := 0; i+1 < len(extra); i += 2 {
		p[fmt.Sprint(extra[i])] = extra[i+1]
	}
	return obligation(egress.ObligationApproval, p)
}

func pol(id string, rules ...policy.Rule) policy.Policy { return policy.Policy{ID: id, Rules: rules} }

func grant(policies ...policy.Policy) policy.Layer {
	return policy.Layer{Name: "grants", Mode: policy.Grant, Policies: policies}
}

func guard(name string, policies ...policy.Policy) policy.Layer {
	return policy.Layer{Name: name, Mode: policy.Guard, Policies: policies}
}

func compile(tb testing.TB, layers ...policy.Layer) *egress.Rules {
	tb.Helper()
	rules, err := egress.Compile(context.Background(), policy.Set{Layers: layers})
	if err != nil {
		tb.Fatalf("Compile: %v", err)
	}
	return rules
}

func emergency(tb testing.TB, policies ...policy.Policy) *egress.Rules {
	tb.Helper()
	rules, err := egress.CompileEmergency(context.Background(), policies)
	if err != nil {
		tb.Fatalf("CompileEmergency: %v", err)
	}
	return rules
}

// source serves whatever the test set last.
type source struct {
	mu    sync.Mutex
	rules *egress.Rules
	err   error
}

func serve(rules *egress.Rules) *source { return &source{rules: rules} }

func (s *source) Get() (live.Snapshot[*egress.Rules], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return live.Snapshot[*egress.Rules]{}, s.err
	}
	return live.Snapshot[*egress.Rules]{Value: s.rules, Sequence: 1}, nil
}

func (s *source) set(rules *egress.Rules, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules, s.err = rules, err
}

// decider has an empty emergency document.
func decider(tb testing.TB, rules *egress.Rules, opts ...egress.Option) *egress.Decider {
	tb.Helper()
	d, err := egress.New(serve(rules), serve(emergency(tb)), opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return d
}

func identity() gateway.Identity {
	return gateway.Identity{ID: "agent", Tenant: "blue", Attributes: map[string]string{"team": "build"}}
}

func connectOp(name string) gateway.Operation {
	return gateway.Operation{
		Identity: identity(), Protocol: gateway.ProtocolConnect, Entry: gateway.EntryProxy,
		Host: name, Port: 443, FlowID: "flw_connect",
	}
}

// requestOp is an inspected request with a body of no bytes.
func requestOp(method, path string) gateway.Operation {
	return withBody(gateway.Operation{
		Identity: identity(), Protocol: gateway.ProtocolHTTP, Entry: gateway.EntryProxy,
		Host: host, Port: 443, Scheme: "https", Method: method, Path: path, Inspected: true, FlowID: "flw_1",
	}, "")
}

func withBody(op gateway.Operation, body string) gateway.Operation {
	op.BodyDigest = func(_ context.Context, limit int64) ([32]byte, error) {
		if int64(len(body)) > limit {
			return [32]byte{}, gateway.ErrBodyTooLarge
		}
		return sha256Of(body), nil
	}
	return op
}

func sha256Of(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// decide is Decide, and for a first decision also checks that Explain, asked
// before, answers the same. Explain never looks at approvals, so what waits for
// one is left out.
func decide(tb testing.TB, d *egress.Decider, op gateway.Operation, first bool) gateway.Verdict {
	tb.Helper()
	var explained egress.Explanation
	var explainErr error
	if first {
		explained, explainErr = d.Explain(context.Background(), op)
	}
	v, err := d.Decide(context.Background(), op, first)
	if err != nil {
		tb.Fatalf("Decide: %v", err)
	}
	if first && (explainErr != nil || explained.Verdict.Code != egress.CodeApprovalRequired) {
		if explainErr != nil || !reflect.DeepEqual(explained.Verdict, v) {
			tb.Errorf("Explain: %+v, %v; Decide: %+v", explained.Verdict, explainErr, v)
		}
	}
	return v
}

// members says who may approve for a group.
func members(_ context.Context, actor, group string, _ approval.Operation) (bool, error) {
	groups := map[string]string{"maria": "maintainers", "marek": "maintainers", "sam": "security"}
	return groups[actor] == group, nil
}

func manager(tb testing.TB) *approval.Manager {
	tb.Helper()
	m, err := approval.New(approval.NewMemoryStore(), members)
	if err != nil {
		tb.Fatalf("approval.New: %v", err)
	}
	return m
}

func approve(tb testing.TB, m *approval.Manager, id, actor string) {
	tb.Helper()
	if _, err := m.Decide(context.Background(), id, approval.Vote{Actor: actor, Approve: true}); err != nil {
		tb.Fatalf("approve as %s: %v", actor, err)
	}
}
