package policy_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

func TestStandardFunctions(t *testing.T) {
	t.Parallel()
	holds := []string{
		`glob("a/*", "a/b") and not glob("a/*", "a/b/c")`,
		`cidrContains("10.0.0.0/8", "10.1.2.3") and not cidrContains("10.0.0.0/8", "11.0.0.1")`,
		`cidrContains("10.0.0.0/8", "::ffff:10.0.0.1")`,
		`hostMatches("example.com", "EXAMPLE.com") and hostMatches("*.example.com", "a.example.com")`,
		`not hostMatches("*.example.com", "example.com") and not hostMatches("*.example.com", "a.b.example.com")`,
		`not hostMatches("*example.com", "badexample.com") and not hostMatches("", "")`,
		`semverCompare("v1.2.3", "1.2.3+build.1") == 0 and semverCompare("1.10.0", "1.9.0") == 1`,
		`semverCompare("1.0.0-alpha", "1.0.0") == -1 and semverCompare("1.0.0", "1.0.0-rc.1") == 1`,
		`semverCompare("1.0.0-alpha.1", "1.0.0-alpha.beta") == -1 and semverCompare("1.0.0-beta.11", "1.0.0-beta.2") == 1`,
		`semverCompare("1.0.0-alpha", "1.0.0-alpha.1") == -1 and semverCompare("1.0.0-b", "1.0.0-2") == 1 and semverCompare("1.0.0-a", "1.0.0-a") == 0`,
	}
	fails := []string{
		`glob("[", "a")`, `cidrContains("x", "10.0.0.1")`, `cidrContains("10.0.0.0/8", "x")`,
		`semverCompare("1.2", "1.2.0") == 0`, `semverCompare("01.0.0", "1.0.0") == 0`,
		`semverCompare("1.0.0-01", "1.0.0") == 0`, `semverCompare("1.0.0+", "1.0.0") == 0`,
	}
	e := newEngine(t, policy.WithStandardFunctions())
	for _, when := range holds {
		d, err := compile(t, e, whenRule(when), flags()).Evaluate(t.Context(), map[string]any{})
		if err != nil || d.Effect != policy.EffectAllow {
			t.Errorf("%s: %s %v", when, d.Effect, err)
		}
	}
	for _, when := range fails {
		if _, err := compile(t, e, whenRule(when), flags()).Evaluate(t.Context(), map[string]any{}); !errors.Is(err, policy.ErrIndeterminate) {
			t.Errorf("%s: %v", when, err)
		}
	}
	// They are off unless enabled.
	if _, err := newEngine(t).Compile(t.Context(), whenRule(`glob("a", "a")`), flags()); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Error(err)
	}
	one := newEngine(t, policy.WithStandardFunctions(policy.FuncGlob))
	if _, err := one.Compile(t.Context(), whenRule(`hostMatches("a", "a")`), flags()); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Error(err)
	}
}

func TestRegisteredFunctions(t *testing.T) {
	t.Parallel()
	e := newEngine(t,
		policy.WithFunction("sum", func(x []int) int { return len(x) }, "counts"),
		policy.WithFunction("keys", func(m map[string]string) []string { return []string{m["a"]} }, "reads"),
		policy.WithFunction("wide", func(a int64, b float64) (float64, error) { return float64(a) + b, nil }, "adds"),
		policy.WithFunction("older", func(t time.Time, d time.Duration) bool { return d > 0 && !t.IsZero() }, "ages"),
		policy.WithFunction("bad", func() any { return func() {} }, "returns a function"),
		policy.WithFunction("strs", func(x []string) bool { return len(x) == 1 }, "counts"),
	)
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{"any": {}}}
	in := map[string]any{"any": []any{1, "x"}}
	for when, fails := range map[string]bool{
		`sum([1, 2]) == 2 and wide(1, 2) == 3 and older(now, duration("1s"))`: false,
		`strs(["a"])`: false,
		`strs(any)`:   true,
		`bad() == 1`:  true,
	} {
		d, err := compile(t, e, whenRule(when), schema).Evaluate(t.Context(), in)
		if fails != errors.Is(err, policy.ErrIndeterminate) || (!fails && d.Effect != policy.EffectAllow) {
			t.Errorf("%s: %s %v", when, d.Effect, err)
		}
	}
	m := compile(t, e, whenRule(`keys(any)[0] == "v"`), schema)
	if d, err := m.Evaluate(t.Context(), map[string]any{"any": map[string]any{"a": "v"}}); err != nil || d.Effect != policy.EffectAllow {
		t.Errorf("%s %v", d.Effect, err)
	}
	if _, err := e.Compile(t.Context(), whenRule("true"), flags("sum")); !errors.Is(err, policy.ErrInvalidSchema) {
		t.Error(err)
	}
}

func TestOptions(t *testing.T) {
	t.Parallel()
	f := func() bool { return true }
	object := &policy.Schema{Type: policy.TypeObject}
	tests := map[string][]policy.Option{
		"negative limit":    {policy.WithLimits(policy.Limits{MaxRules: -1})},
		"nil clock":         {policy.WithClock(nil)},
		"type name":         {policy.WithResultType("A", nil)},
		"result twice":      {policy.WithResultType("a", nil), policy.WithResultType("a", nil)},
		"obligation twice":  {policy.WithObligationType("a", nil, policy.Single), policy.WithObligationType("a", nil, policy.Single)},
		"no merge":          {policy.WithObligationType("a", nil, 0)},
		"obligation name":   {policy.WithObligationType("", nil, policy.Single)},
		"builtin name":      {policy.WithFunction("len", f, "x")},
		"reserved name":     {policy.WithFunction("now", f, "x")},
		"function twice":    {policy.WithFunction("f", f, "x"), policy.WithFunction("f", f, "x")},
		"no description":    {policy.WithFunction("f", f, "")},
		"not a function":    {policy.WithFunction("f", 1, "x")},
		"no result":         {policy.WithFunction("f", func() {}, "x")},
		"second not error":  {policy.WithFunction("f", func() (int, int) { return 0, 0 }, "x")},
		"variadic":          {policy.WithFunction("f", func(...int) int { return 0 }, "x")},
		"parameter type":    {policy.WithFunction("f", func(struct{}) int { return 0 }, "x")},
		"result type":       {policy.WithFunction("f", func() chan int { return nil }, "x")},
		"unknown standard":  {policy.WithStandardFunctions("x")},
		"standard repeated": {policy.WithStandardFunctions(policy.FuncGlob, policy.FuncGlob)},
	}
	for name, opts := range tests {
		if _, err := policy.New(opts...); !errors.Is(err, policy.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, opt := range map[string]policy.Option{
		"result not object": policy.WithResultType("a", &policy.Schema{Type: policy.TypeString}),
		"obligation schema": policy.WithObligationType("a", &policy.Schema{Type: "x"}, policy.Single),
	} {
		if _, err := policy.New(opt); !errors.Is(err, policy.ErrInvalidSchema) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := policy.New(policy.WithResultType("a", object)); err != nil {
		t.Error(err)
	}
	// The zero Engine and the zero Program.
	var zero policy.Engine
	p, err := zero.Compile(t.Context(), whenRule("true"), flags())
	if err != nil {
		t.Fatal(err)
	}
	if d, err := p.Evaluate(t.Context(), map[string]any{}); err != nil || d.Effect != policy.EffectAllow {
		t.Error(d.Effect, err)
	}
	var none policy.Program
	if _, err := none.Evaluate(t.Context(), nil); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Error(err)
	}
}

func TestTypedResults(t *testing.T) {
	t.Parallel()
	schema := flags("x")
	schema.Fields["hours"] = &policy.Schema{Type: policy.TypeInt, Required: true}
	schema.Fields["pool"] = &policy.Schema{Type: policy.TypeString}
	p := policy.Policy{ID: "p", Strategy: policy.FirstApplicable, Rules: []policy.Rule{{ID: "r", Result: policy.RuleResult{
		Type: "schedule", Compute: map[string]string{"max_hours": "hours * 2", "pool": "pool"},
	}}}}
	prog := compile(t, newEngine(t), grant(p), schema)
	d, err := prog.Evaluate(t.Context(), map[string]any{"hours": 3, "pool": "gpu"})
	if err != nil || fmt.Sprint(d.Results) != "[{schedule map[max_hours:6 pool:gpu]}]" {
		t.Fatalf("%v %v", d.Results, err)
	}
	for name, in := range map[string]map[string]any{
		"missing":  {"hours": 3},
		"overflow": {"hours": 3, "pool": ""},
	} {
		d, err := prog.Evaluate(t.Context(), in)
		if name == "missing" && (!errors.Is(err, policy.ErrMissingAttribute) || d.Results != nil) {
			t.Errorf("%s: %v %v", name, d.Results, err)
		}
	}
	// Computed values are checked against the type.
	p.Rules[0].Result.Compute = map[string]string{"max_hours": "hours / 2", "pool": `"a"`}
	var ee *policy.EvalError
	if _, err := compile(t, newEngine(t), grant(p), schema).Evaluate(t.Context(), map[string]any{"hours": 3}); !errors.As(err, &ee) || ee.Field != "result" {
		t.Error(err)
	}
	p.Rules[0].Result.Compute = map[string]string{"max_hours": "x?.y", "pool": `"a"`}
	if _, err := compile(t, newEngine(t), grant(p), policy.Dynamic()).Evaluate(t.Context(), map[string]any{}); !errors.As(err, &ee) || ee.Field != "compute.max_hours" {
		t.Error(err)
	}
	// A failing default of a typed policy is indeterminate.
	q := policy.Policy{ID: "q", Strategy: policy.CollectAll, Default: &policy.RuleResult{Type: "schedule", Compute: map[string]string{"max_hours": "hours", "pool": "pool"}}}
	if _, err := compile(t, newEngine(t), grant(q), schema).Evaluate(t.Context(), map[string]any{"hours": 1}); !errors.Is(err, policy.ErrIndeterminate) {
		t.Error(err)
	}
}

// Decisions do not share values with the program or with each other.
func TestDecisionIsPrivate(t *testing.T) {
	t.Parallel()
	r := rule("r", "true", policy.EffectAllow)
	r.Result.Obligations = []policy.Obligation{{Type: "credential.use", Parameters: map[string]any{"reference": "a"}}}
	p := compile(t, newEngine(t), grant(policy.Policy{ID: "p", Rules: []policy.Rule{r}}), flags())
	first, err := p.Evaluate(t.Context(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	first.Obligations[0].Parameters["reference"] = "b"
	second, err := p.Evaluate(t.Context(), map[string]any{})
	if err != nil || second.Obligations[0].Parameters["reference"] != "a" {
		t.Fatal(second.Obligations, err)
	}
}
