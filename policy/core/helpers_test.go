package policy_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

func newEngine(tb testing.TB, opts ...policy.Option) *policy.Engine {
	tb.Helper()
	text := &policy.Schema{Type: policy.TypeString, Required: true}
	base := []policy.Option{
		policy.WithObligationType("credential.use", &policy.Schema{
			Type:   policy.TypeObject,
			Fields: map[string]*policy.Schema{"reference": text},
		}, policy.Repeat),
		policy.WithObligationType("approval.require", &policy.Schema{
			Type: policy.TypeObject,
			Fields: map[string]*policy.Schema{
				"approvers": text,
				"count":     {Type: policy.TypeInt, Required: true},
			},
		}, policy.Single),
		policy.WithObligationType("log", nil, policy.Repeat),
		policy.WithResultType("schedule", &policy.Schema{
			Type: policy.TypeObject,
			Fields: map[string]*policy.Schema{
				"pool":      text,
				"max_hours": {Type: policy.TypeInt, Required: true},
			},
		}),
		policy.WithResultType("route", &policy.Schema{
			Type:   policy.TypeObject,
			Fields: map[string]*policy.Schema{"to": text},
		}),
	}
	e, err := policy.New(append(base, opts...)...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return e
}

func compile(tb testing.TB, e *policy.Engine, set policy.Set, schema *policy.Schema) *policy.Program {
	tb.Helper()
	p, err := e.Compile(tb.Context(), set, schema)
	if err != nil {
		tb.Fatalf("Compile: %v", err)
	}
	return p
}

// flags is a schema of optional bools: reading one that is absent fails.
func flags(names ...string) *policy.Schema {
	s := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{}}
	for _, n := range names {
		s.Fields[n] = &policy.Schema{Type: policy.TypeBool}
	}
	return s
}

func grant(policies ...policy.Policy) policy.Set {
	return policy.Set{Layers: []policy.Layer{{Name: "base", Mode: policy.Grant, Policies: policies}}}
}

func rule(id, when string, effect policy.Effect) policy.Rule {
	return policy.Rule{ID: id, When: when, Result: policy.RuleResult{Effect: effect}}
}

// whenRule is a grant with one allow rule under the condition.
func whenRule(when string) policy.Set {
	return grant(policy.Policy{ID: "p", Rules: []policy.Rule{rule("r", when, policy.EffectAllow)}})
}
