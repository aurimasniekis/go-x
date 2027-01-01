package policy_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

// The outcomes of the truth tables.
const (
	aa = "allow"
	rr = "require_approval"
	dd = "deny"
	no = "none"
	ee = "indeterminate"
)

var effects = map[string]policy.Effect{aa: policy.EffectAllow, rr: policy.EffectRequireApproval, dd: policy.EffectDeny}

// cell is a rule that gives the outcome: "-" does not match, "E" fails.
func cell(id, outcome string) policy.Rule {
	switch outcome {
	case no:
		return rule(id, "false", policy.EffectAllow)
	case ee:
		// The attribute is absent from the input.
		return rule(id, "broken", policy.EffectAllow)
	}
	return rule(id, "true", effects[outcome])
}

func decide(t *testing.T, set policy.Set) string {
	t.Helper()
	d, err := compile(t, newEngine(t), set, flags("broken")).Evaluate(t.Context(), map[string]any{})
	switch {
	case errors.Is(err, policy.ErrIndeterminate):
		if d.Effect != policy.EffectNone || d.Permit() == nil {
			t.Fatalf("indeterminate decision permits: %+v", d)
		}
		return ee
	case err != nil:
		t.Fatalf("Evaluate: %v", err)
	}
	return d.Effect.String()
}

func single(name string, mode policy.Mode, outcome string) policy.Layer {
	return policy.Layer{Name: name, Mode: mode, Policies: []policy.Policy{{ID: name, Rules: []policy.Rule{cell("r", outcome)}}}}
}

// An indeterminate layer refuses like a deny: Evaluate returns
// ErrIndeterminate and the zero Decision, unless some layer denies.
func TestLayerTable(t *testing.T) {
	t.Parallel()
	columns := []string{aa, rr, dd, no, ee}
	table := map[string][]string{ // guard: results for the grant columns
		aa: {aa, rr, dd, dd, ee},
		rr: {rr, rr, dd, dd, ee},
		dd: {dd, dd, dd, dd, dd},
		no: {aa, rr, dd, dd, ee},
		ee: {ee, ee, dd, ee, ee},
	}
	for guard, row := range table {
		for i, g := range columns {
			t.Run(guard+"/"+g, func(t *testing.T) {
				t.Parallel()
				// Both orders: the order of layers never changes the effect.
				a, b := single("guard", policy.Guard, guard), single("grant", policy.Grant, g)
				for _, layers := range [][]policy.Layer{{a, b}, {b, a}} {
					if got := decide(t, policy.Set{Layers: layers}); got != row[i] {
						t.Errorf("guard %s, grant %s = %s, want %s", guard, g, got, row[i])
					}
				}
			})
		}
	}
}

func TestEmptySetDenies(t *testing.T) {
	t.Parallel()
	d, err := compile(t, newEngine(t), policy.Set{}, flags()).Evaluate(t.Context(), map[string]any{})
	if err != nil || d.Effect != policy.EffectDeny || d.Reasons[0].Text != policy.ReasonNoMatch {
		t.Fatalf("got %+v, %v", d, err)
	}
	if !errors.Is(d.Permit(), policy.ErrDenied) || !errors.Is(policy.Decision{}.Permit(), policy.ErrDenied) {
		t.Fatal("permitted")
	}
	// A guard alone grants nothing.
	set := policy.Set{Layers: []policy.Layer{single("guard", policy.Guard, aa)}}
	d, err = compile(t, newEngine(t), set, flags("broken")).Evaluate(t.Context(), map[string]any{})
	if err != nil || d.Effect != policy.EffectDeny || d.Reasons[0].Text != policy.ReasonNoGrant {
		t.Fatalf("got %+v, %v", d, err)
	}
}

// strictness orders outcomes by what they let happen.
func strictness(outcome string) int {
	return map[string]int{aa: 0, rr: 1, dd: 2, ee: 2}[outcome]
}

func TestGuardNeverWeakens(t *testing.T) {
	t.Parallel()
	outcomes := []string{aa, rr, dd, no, ee}
	strategies := []policy.Strategy{policy.DenyOverrides, policy.AllowOverrides, policy.FirstApplicable, policy.HighestPriority}
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed seed makes the cases reproducible
	layer := func(name string, mode policy.Mode) policy.Layer {
		l := policy.Layer{Name: name, Mode: mode}
		for i := range 1 + r.IntN(3) {
			p := policy.Policy{ID: fmt.Sprintf("%s-%d", name, i), Strategy: strategies[r.IntN(len(strategies))]}
			for j := range r.IntN(4) {
				c := cell(fmt.Sprintf("r%d", j), outcomes[r.IntN(len(outcomes))])
				if p.Strategy == policy.HighestPriority {
					c.Priority = r.IntN(3)
				}
				p.Rules = append(p.Rules, c)
			}
			if r.IntN(3) == 0 {
				p.Default = &policy.RuleResult{Effect: effects[outcomes[r.IntN(3)]]}
			}
			l.Policies = append(l.Policies, p)
		}
		return l
	}
	for i := range 600 {
		var set policy.Set
		for j := range r.IntN(3) {
			mode := policy.Grant
			if r.IntN(3) == 0 {
				mode = policy.Guard
			}
			set.Layers = append(set.Layers, layer(fmt.Sprintf("l%d", j), mode))
		}
		before := decide(t, set)
		at := r.IntN(len(set.Layers) + 1)
		guarded := policy.Set{Layers: slices.Insert(slices.Clone(set.Layers), at, layer("extra", policy.Guard))}
		after := decide(t, guarded)
		if strictness(after) < strictness(before) {
			t.Fatalf("case %d: a guard turned %s into %s:\n%+v", i, before, after, guarded)
		}
	}
}

func TestStrategyTables(t *testing.T) {
	t.Parallel()
	columns := []string{aa, rr, dd, no, ee}
	// Rows are the first rule, columns the second. "none" has no default, so
	// the set denies; in the tables it is written as such.
	tables := map[policy.Strategy][5][5]string{
		policy.DenyOverrides: {
			{aa, rr, dd, aa, ee},
			{rr, rr, dd, rr, ee},
			{dd, dd, dd, dd, dd},
			{aa, rr, dd, no, ee},
			{ee, ee, dd, ee, ee},
		},
		policy.AllowOverrides: {
			{aa, aa, aa, aa, aa},
			{aa, rr, rr, rr, ee},
			{aa, rr, dd, dd, ee},
			{aa, rr, dd, no, ee},
			{aa, ee, ee, ee, ee},
		},
		policy.FirstApplicable: {
			{aa, aa, aa, aa, aa},
			{rr, rr, rr, rr, rr},
			{dd, dd, dd, dd, dd},
			{aa, rr, dd, no, ee},
			{ee, ee, ee, ee, ee},
		},
	}
	// Equal priorities combine like deny_overrides.
	tables[policy.HighestPriority] = tables[policy.DenyOverrides]
	// "E" in the deny row or column is a rule that fails, whatever its effect.
	for strategy, table := range tables {
		for i, first := range columns {
			for j, second := range columns {
				t.Run(fmt.Sprintf("%s/%s/%s", strategy, first, second), func(t *testing.T) {
					t.Parallel()
					p := policy.Policy{ID: "p", Strategy: strategy, Rules: []policy.Rule{cell("a", first), cell("b", second)}}
					want := table[i][j]
					if want == no {
						want = dd
					}
					if got := decide(t, grant(p)); got != want {
						t.Errorf("got %s, want %s", got, want)
					}
					// The default applies to "none" only.
					p.Default = &policy.RuleResult{Effect: policy.EffectRequireApproval}
					if table[i][j] == no {
						want = rr
					}
					if got := decide(t, grant(p)); got != want {
						t.Errorf("with default: got %s, want %s", got, want)
					}
				})
			}
		}
	}
}

func TestHighestPriorityGroups(t *testing.T) {
	t.Parallel()
	with := func(priority int, r policy.Rule) policy.Rule {
		r.Priority = priority
		return r
	}
	tests := []struct {
		name  string
		rules []policy.Rule
		want  string
	}{
		{"higher allow beats lower deny", []policy.Rule{cell("low", dd), with(1, cell("high", aa))}, aa},
		{"higher no match falls through", []policy.Rule{cell("low", rr), with(1, cell("high", no))}, rr},
		{"higher error stops", []policy.Rule{cell("low", aa), with(1, cell("high", ee))}, ee},
		{"deny within the group", []policy.Rule{with(2, cell("a", aa)), with(2, cell("b", dd)), cell("c", aa)}, dd},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := policy.Policy{ID: "p", Strategy: policy.HighestPriority, Rules: tt.rules}
			if got := decide(t, grant(p)); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestTypedStrategies(t *testing.T) {
	t.Parallel()
	route := func(id, when, to string, priority int) policy.Rule {
		return policy.Rule{ID: id, When: when, Priority: priority, Result: policy.RuleResult{Type: "route", Parameters: map[string]any{"to": to}}}
	}
	fallback := &policy.RuleResult{Type: "route", Parameters: map[string]any{"to": "default"}}
	a, b, skip := route("a", "true", "a", 0), route("b", "true", "b", 0), route("s", "false", "s", 0)
	broken := route("e", "broken", "e", 0)
	tests := []struct {
		name     string
		strategy policy.Strategy
		rules    []policy.Rule
		fallback *policy.RuleResult
		want     []string
		fails    bool
	}{
		{name: "collect all in order", strategy: policy.CollectAll, rules: []policy.Rule{a, skip, b}, want: []string{"a", "b"}},
		{name: "collect all fails on any error", strategy: policy.CollectAll, rules: []policy.Rule{a, broken}, fails: true},
		{name: "collect all nothing", strategy: policy.CollectAll, rules: []policy.Rule{skip}},
		{name: "collect all default", strategy: policy.CollectAll, rules: []policy.Rule{skip}, fallback: fallback, want: []string{"default"}},
		{name: "first applicable", strategy: policy.FirstApplicable, rules: []policy.Rule{skip, b, broken}, want: []string{"b"}},
		{name: "first applicable fails", strategy: policy.FirstApplicable, rules: []policy.Rule{broken, a}, fails: true},
		{name: "highest priority", strategy: policy.HighestPriority, rules: []policy.Rule{a, route("h", "true", "h", 5)}, want: []string{"h"}},
		{name: "equal priorities", strategy: policy.HighestPriority, rules: []policy.Rule{a, b}, fails: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := policy.Policy{ID: "p", Strategy: tt.strategy, Rules: tt.rules, Default: tt.fallback}
			d, err := compile(t, newEngine(t), grant(p), flags("broken")).Evaluate(t.Context(), map[string]any{})
			if tt.fails != errors.Is(err, policy.ErrIndeterminate) || (!tt.fails && err != nil) {
				t.Fatalf("error: %v", err)
			}
			var got []string
			for _, r := range d.Results {
				to, _ := r.Parameters["to"].(string)
				got = append(got, to)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
			if d.Effect != policy.EffectNone || d.Permit() == nil {
				t.Errorf("a typed decision permits: %+v", d)
			}
		})
	}
}

func TestObligationsTaken(t *testing.T) {
	t.Parallel()
	with := func(r policy.Rule, ref string) policy.Rule {
		r.Result.Obligations = []policy.Obligation{{Type: "credential.use", Parameters: map[string]any{"reference": ref}}}
		return r
	}
	allow := with(rule("allow", "true", policy.EffectAllow), "read")
	approval := with(rule("approval", "true", policy.EffectRequireApproval), "write")
	tests := []struct {
		name     string
		strategy policy.Strategy
		rules    []policy.Rule
		want     []string
	}{
		{"approval also carries the allow", policy.DenyOverrides, []policy.Rule{allow, approval}, []string{"read", "write"}},
		{"stricter than the result is left out", policy.AllowOverrides, []policy.Rule{allow, approval}, []string{"read"}},
		{"only the deciding rule", policy.FirstApplicable, []policy.Rule{allow, approval}, []string{"read"}},
		{"a deny carries none", policy.DenyOverrides, []policy.Rule{allow, rule("deny", "true", policy.EffectDeny)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			set := grant(policy.Policy{ID: "p", Strategy: tt.strategy, Rules: tt.rules})
			d, err := compile(t, newEngine(t), set, flags()).Evaluate(t.Context(), map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, o := range d.Obligations {
				ref, _ := o.Parameters["reference"].(string)
				got = append(got, ref)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSingleObligations(t *testing.T) {
	t.Parallel()
	need := func(id string, count int) policy.Rule {
		r := rule(id, "true", policy.EffectRequireApproval)
		o := policy.Obligation{Type: "approval.require", Parameters: map[string]any{"approvers": "m", "count": count}}
		r.Result.Obligations = []policy.Obligation{o}
		r.Result.Advice = []policy.Obligation{{Type: "log"}}
		return r
	}
	eval := func(t *testing.T, rules ...policy.Rule) (policy.Decision, error) {
		t.Helper()
		p := compile(t, newEngine(t), grant(policy.Policy{ID: "p", Rules: rules}), flags())
		return p.Evaluate(t.Context(), map[string]any{})
	}
	d, err := eval(t, need("a", 1), need("b", 1))
	if err != nil || len(d.Obligations) != 1 || len(d.Advice) != 2 {
		t.Fatalf("identical: %+v, %v", d, err)
	}
	d, err = eval(t, need("a", 1), need("b", 2))
	var conflict *policy.ConflictError
	if !errors.Is(err, policy.ErrIndeterminate) || !errors.As(err, &conflict) || conflict.Type != "approval.require" {
		t.Fatalf("different: %+v, %v", d, err)
	}
	if d.Effect != policy.EffectNone {
		t.Fatalf("effect %s", d.Effect)
	}
}
