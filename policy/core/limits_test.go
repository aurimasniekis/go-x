package policy_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

func limitsSchema() *policy.Schema {
	text := &policy.Schema{Type: policy.TypeString}
	return &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"s": text, "list": {Type: policy.TypeList, Items: text},
	}}
}

// Each limit is tried at the largest accepted value and one above it.
func TestCompileLimits(t *testing.T) {
	t.Parallel()
	// "true" behind n negations has n+1 nodes.
	nodes := func(n int) string { return strings.Repeat("!", n-1) + "true" }
	length := func(n int) string { return "true" + strings.Repeat(" ", n-4) }
	rules := func(n int) policy.Set {
		p := policy.Policy{ID: "p"}
		for i := range n {
			p.Rules = append(p.Rules, rule(fmt.Sprint("r", i), "", policy.EffectAllow))
		}
		return grant(p)
	}
	// One regular expression over the longest string costs 2,000 steps.
	matches := func(n int) policy.Set {
		p := policy.Policy{ID: "p"}
		for i := range n {
			p.Rules = append(p.Rules, rule(fmt.Sprint("r", i), `s matches "x"`, policy.EffectAllow))
		}
		return grant(p)
	}
	tests := []struct {
		name       string
		limits     policy.Limits
		ok, beyond policy.Set
	}{
		{name: "expression bytes", ok: whenRule(length(4096)), beyond: whenRule(length(4097))},
		{name: "nodes", ok: whenRule(nodes(500)), beyond: whenRule(nodes(501))},
		{name: "rules", ok: rules(200), beyond: rules(201)},
		{name: "depth", limits: policy.Limits{MaxSteps: 10_000_000}, ok: whenRule("any(list, any(list, # == s))"), beyond: whenRule("any(list, any(list, any(list, # == s)))")},
		{name: "steps", limits: policy.Limits{MaxSteps: 10_000}, ok: matches(5), beyond: matches(6)},
		{name: "one scan in a loop", ok: whenRule(`any(list, # matches "x")`), beyond: whenRule(`any(list, any(list, # matches "x"))`)},
		{name: "triple loop", limits: policy.Limits{MaxDepth: 10}, ok: whenRule("all(list, all(list, true))"), beyond: whenRule("all(list, all(list, all(list, true)))")},
		{name: "set bytes", limits: policy.Limits{MaxSetBytes: 200}, ok: rules(1), beyond: rules(5)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEngine(t, policy.WithLimits(tt.limits))
			if _, err := e.Compile(t.Context(), tt.ok, limitsSchema()); err != nil {
				t.Errorf("at the limit: %v", err)
			}
			if _, err := e.Compile(t.Context(), tt.beyond, limitsSchema()); !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Errorf("beyond the limit: %v", err)
			}
		})
	}
}

// A field that allows longer strings raises the charge of every scan.
func TestLongFieldRaisesCharge(t *testing.T) {
	t.Parallel()
	schema := limitsSchema()
	set := whenRule(`any(list, # matches "x")`)
	e := newEngine(t)
	if _, err := e.Compile(t.Context(), set, schema); err != nil {
		t.Fatal(err)
	}
	schema.Fields["long"] = &policy.Schema{Type: policy.TypeString, MaxLength: 8192}
	if _, err := e.Compile(t.Context(), set, schema); err == nil {
		t.Fatal("compiled")
	}
	p := compile(t, e, whenRule("true"), schema)
	if _, err := p.Evaluate(t.Context(), map[string]any{"long": strings.Repeat("a", 8192)}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Evaluate(t.Context(), map[string]any{"long": strings.Repeat("a", 8193)}); !errors.Is(err, policy.ErrInvalidInput) {
		t.Fatal(err)
	}
}

func TestInputLimits(t *testing.T) {
	t.Parallel()
	list := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = 1
		}
		return out
	}
	object := func(n int) map[string]any {
		out := map[string]any{}
		for i := range n {
			out[strconv.Itoa(i)] = 1
		}
		return out
	}
	deep := func(n int) any {
		var v any = 1
		for range n {
			v = []any{v}
		}
		return v
	}
	tests := []struct {
		name       string
		ok, beyond any
	}{
		{"list items", list(1000), list(1001)},
		{"object members", object(1000), object(1001)},
		// The input object is level 0.
		{"depth", deep(15), deep(17)},
		{"string", strings.Repeat("a", 4096), strings.Repeat("a", 4097)},
		{"key", map[string]any{strings.Repeat("a", 4096): 1}, map[string]any{strings.Repeat("a", 4097): 1}},
	}
	p := compile(t, newEngine(t), whenRule("true"), policy.Dynamic())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := p.Evaluate(t.Context(), map[string]any{"v": tt.ok}); err != nil {
				t.Errorf("at the limit: %v", err)
			}
			if _, err := p.Evaluate(t.Context(), map[string]any{"v": tt.beyond}); !errors.Is(err, policy.ErrInvalidInput) {
				t.Errorf("beyond the limit: %v", err)
			}
		})
	}
	t.Run("total bytes", func(t *testing.T) {
		t.Parallel()
		// 8 per value, plus the key and the string itself.
		p := compile(t, newEngine(t, policy.WithLimits(policy.Limits{MaxInputBytes: 100})), whenRule("true"), policy.Dynamic())
		if _, err := p.Evaluate(t.Context(), map[string]any{"v": strings.Repeat("a", 83)}); err != nil {
			t.Error(err)
		}
		if _, err := p.Evaluate(t.Context(), map[string]any{"v": strings.Repeat("a", 84)}); !errors.Is(err, policy.ErrInvalidInput) {
			t.Error(err)
		}
	})
}

// Parameters and literal lists are bounded like input, so the cost bound holds.
func TestLoopedConstantsAreBounded(t *testing.T) {
	t.Parallel()
	e := newEngine(t, policy.WithLimits(policy.Limits{MaxItems: 11, MaxSteps: 22}))
	p := policy.Policy{ID: "p", Params: map[string]any{"list": []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}}}
	if _, err := e.Compile(t.Context(), grant(p), flags()); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Errorf("long parameter list: %v", err)
	}
	if _, err := e.Compile(t.Context(), whenRule("all([1, 2, 3, 4, 5, 6, 7, 8, 9, 10], true)"), flags()); err != nil {
		t.Errorf("ten steps: %v", err)
	}
	if _, err := e.Compile(t.Context(), whenRule("all([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11], true)"), flags()); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Errorf("eleven steps: %v", err)
	}
	if _, err := e.Compile(t.Context(), whenRule("1 in [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]"), flags()); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Errorf("long literal: %v", err)
	}
	_, err := e.Compile(t.Context(), whenRule("1 in [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]"), flags())
	if err == nil || !strings.Contains(err.Error(), "a list literal has more than 11 items") {
		t.Errorf("long literal: %v", err)
	}
}

// A cyclic input ends at the depth limit.
func TestCyclicInput(t *testing.T) {
	t.Parallel()
	m := map[string]any{}
	m["m"] = m
	p := compile(t, newEngine(t), whenRule("true"), policy.Dynamic())
	if _, err := p.Evaluate(t.Context(), m); !errors.Is(err, policy.ErrInvalidInput) {
		t.Fatal(err)
	}
}

// The context is checked between rules, not inside an expression.
func TestContextBetweenRules(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := 0
	e := newEngine(t, policy.WithFunction("stop", func() bool { ran++; cancel(); return true }, "cancels"))
	p := compile(t, e, grant(policy.Policy{ID: "p", Rules: []policy.Rule{
		rule("a", "stop()", policy.EffectAllow), rule("b", "stop()", policy.EffectAllow),
	}}), flags())
	d, err := p.Evaluate(ctx, map[string]any{})
	if !errors.Is(err, context.Canceled) || ran != 1 || d.Permit() == nil {
		t.Fatalf("%d %+v %v", ran, d, err)
	}
	if _, err := p.Evaluate(ctx, map[string]any{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
