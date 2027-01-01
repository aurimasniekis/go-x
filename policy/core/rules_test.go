package policy_test

import (
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

// Rules lists what can run, in evaluation order, with disabled ones marked.
func TestProgramRules(t *testing.T) {
	t.Parallel()
	off := rule("off", "", policy.EffectAllow)
	off.Disabled = true
	low, high := rule("low", "", policy.EffectAllow), rule("high", "", policy.EffectAllow)
	high.Priority = 1
	p := compile(t, newEngine(t), grant(
		policy.Policy{
			ID: "ordered", Strategy: policy.HighestPriority, Rules: []policy.Rule{low, off, high},
			Default: &policy.RuleResult{Effect: policy.EffectDeny},
		},
		policy.Policy{ID: "disabled", Disabled: true, Rules: []policy.Rule{rule("r", "", policy.EffectAllow)}, Default: &policy.RuleResult{Effect: policy.EffectDeny}},
	), flags())
	ref := func(id, name string, disabled bool) policy.RuleRef {
		return policy.RuleRef{Layer: "project", Policy: id, Rule: name, Disabled: disabled}
	}
	want := []policy.RuleRef{
		ref("ordered", "high", false), ref("ordered", "low", false), ref("ordered", "off", true), ref("ordered", "", false),
		ref("disabled", "r", true), ref("disabled", "", true),
	}
	got := p.Rules()
	for i := range want {
		want[i].Layer = got[0].Layer
	}
	if !slices.Equal(got, want) {
		t.Errorf("Rules() = %+v, want %+v", got, want)
	}
}
