package policy_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

type credentials struct {
	Token string `json:"token" policy:"sensitive"`
	User  string `json:"user"`
}

type login struct {
	Auth    credentials            `json:"auth"`
	Items   []credentials          `json:"items"`
	Keys    map[string]credentials `json:"keys"`
	Secret  map[string]any         `json:"secret" policy:"sensitive"`
	Level   int                    `json:"level"`
	Comment *string                `json:"comment"`
}

const secret = "hunter2-very-secret"

// Sensitive values never appear in a trace, an error or an observation.
func TestSensitiveValues(t *testing.T) {
	t.Parallel()
	schema, err := policy.SchemaOf[login]()
	if err != nil {
		t.Fatal(err)
	}
	in := login{
		Auth:   credentials{Token: secret, User: "u"},
		Items:  []credentials{{Token: secret, User: "v"}},
		Keys:   map[string]credentials{"k": {Token: secret, User: "w"}},
		Secret: map[string]any{secret: secret},
	}
	// Each condition reads a sensitive value in another way; several fail.
	conditions := []string{
		`auth.token == "x"`, `auth.token matches "x"`, `int(auth.token) == 1`, `float(auth.token) == 1`,
		`date(auth.token) > now`, `duration(auth.token) > duration("1s")`, `auth != auth`,
		`any(items, .token == "x")`, `items[0].token == "x"`, `items[3].token == "x"`,
		`keys["k"].token == "x"`, `keys.k.token == "x"`, `keys[auth.token].user == "x"`,
		`secret[auth.token] == "x"`, `secret.nope == "x"`, `auth.token + "!" == comment`,
		`fail(auth.token)`, `panics(auth.token)`, `cidrContains(auth.token, auth.token)`,
	}
	var observed []policy.Evaluation
	e := newEngine(t,
		policy.WithStandardFunctions(),
		policy.WithFunction("fail", func(s string) (bool, error) { return false, errors.New("bad " + s) }, "fails"),
		policy.WithFunction("panics", func(s string) bool { panic("bad " + s) }, "panics"),
		policy.WithObserver(func(_ context.Context, ev policy.Evaluation) { observed = append(observed, ev) }),
	)
	for _, when := range conditions {
		p := compile(t, e, whenRule(when), schema)
		d, tr, err := p.Explain(t.Context(), in)
		encoded, jerr := json.Marshal(tr)
		if jerr != nil {
			t.Fatal(jerr)
		}
		all := fmt.Sprint(string(encoded), tr.Text(), err, d)
		for _, ev := range observed {
			all = fmt.Sprint(all, ev.Err, ev.Failures)
		}
		if strings.Contains(all, secret) {
			t.Fatalf("%s leaks: %s", when, all)
		}
		if !strings.Contains(string(encoded), policy.Redacted) {
			t.Errorf("%s: nothing redacted: %s", when, encoded)
		}
	}
	// Input errors name paths, not values or keys below a sensitive field.
	p := compile(t, e, whenRule("true"), schema)
	for name, bad := range map[string]map[string]any{
		"wrong type": {"auth": map[string]any{"token": []any{secret}, "user": "u"}},
		"value":      {"level": secret},
		"under key":  {"secret": map[string]any{secret: func() {}}},
		"long value": {"auth": map[string]any{"token": strings.Repeat(secret, 300)}},
	} {
		_, err := p.Evaluate(t.Context(), bad)
		if !errors.Is(err, policy.ErrInvalidInput) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestExplain(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	schema := flags("broken", "on")
	schema.Fields["note"] = &policy.Schema{Type: policy.TypeString}
	p := policy.Policy{
		ID: "p", Strategy: policy.HighestPriority, Params: map[string]any{"max": 3},
		Rules: []policy.Rule{
			{ID: "low", Result: policy.RuleResult{Effect: policy.EffectAllow}},
			{ID: "high", Priority: 2, When: "on and params.max > 1 and now > date(\"2000-01-01\") and (note ?? \"\") == \"\"", Result: policy.RuleResult{Effect: policy.EffectAllow}},
			{ID: "off", Disabled: true, Result: policy.RuleResult{Effect: policy.EffectDeny}},
			{ID: "bad", Priority: 2, When: "broken", Result: policy.RuleResult{Effect: policy.EffectDeny}},
		},
	}
	low := []policy.Rule{{ID: "low", Result: policy.RuleResult{Effect: policy.EffectAllow}}}
	set := policy.Set{Layers: []policy.Layer{
		{Name: "a", Mode: policy.Grant, Policies: []policy.Policy{p, {ID: "q", Disabled: true, Rules: low}}},
		{Name: "b", Mode: policy.Guard, Policies: []policy.Policy{{ID: "d", Default: &policy.RuleResult{Effect: policy.EffectDeny}}}},
		{Name: "c", Mode: policy.Guard, Policies: []policy.Policy{{ID: "s", Rules: low}}},
	}}
	prog := compile(t, newEngine(t, policy.WithClock(func() time.Time { return now })), set, schema)
	d, tr, err := prog.Explain(t.Context(), map[string]any{"on": true})
	if err != nil || d.Effect != policy.EffectDeny || tr.Revision != prog.Revision() || tr.Effect != d.Effect {
		t.Fatalf("%+v, %v", d, err)
	}
	text := tr.Text()
	for _, want := range []string{
		"effect: deny", "layer a (grant): indeterminate", "policy p: indeterminate", "high: matched",
		"bad: failed: missing attribute broken", "low: skipped (lower_priority)", "off: skipped (disabled)",
		"policy q: none (disabled)", "policy d: deny (default)", "(default): matched",
		"low: skipped (already_decided)", "on = true", "params.max = 3", "now = 2030-01-01",
		"broken is missing", "note is missing",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	// A failed run is explained too.
	_, tr, err = prog.Explain(t.Context(), 7)
	if !errors.Is(err, policy.ErrInvalidInput) || tr == nil || tr.Error == "" || !strings.Contains(tr.Text(), "error: ") {
		t.Fatalf("%v %+v", err, tr)
	}
	conflict := grant(policy.Policy{ID: "p"})
	for i := range 2 {
		r := rule(fmt.Sprint("r", i), "true", policy.EffectAllow)
		r.Result.Obligations = []policy.Obligation{{Type: "approval.require", Parameters: map[string]any{"approvers": "a", "count": i}}}
		conflict.Layers[0].Policies[0].Rules = append(conflict.Layers[0].Policies[0].Rules, r)
	}
	_, tr, err = compile(t, newEngine(t), conflict, flags()).Explain(t.Context(), map[string]any{})
	if !errors.Is(err, policy.ErrIndeterminate) || len(tr.Conflicts) != 1 || !strings.Contains(tr.Text(), "conflict: ") {
		t.Fatalf("%v %+v", err, tr)
	}
}

func TestExplainAgreesWithEvaluate(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // a fixed seed makes the cases reproducible
	conditions := []string{"a", "b", "a and b", "not c", "(b ?? false)", "n > 2", "c or n == 0", "true", "false", "n / n > 0", "s in [\"x\", \"y\"]"}
	strategies := []policy.Strategy{policy.DenyOverrides, policy.AllowOverrides, policy.FirstApplicable, policy.HighestPriority}
	schema := flags("a", "b", "c")
	schema.Fields["n"] = &policy.Schema{Type: policy.TypeInt}
	schema.Fields["s"] = &policy.Schema{Type: policy.TypeString}
	e := newEngine(t)
	compared := 0
	for i := range 500 {
		var set policy.Set
		for l := range 1 + r.IntN(3) {
			layer := policy.Layer{Name: fmt.Sprint("l", l), Mode: []policy.Mode{policy.Grant, policy.Grant, policy.Guard}[r.IntN(3)]}
			for q := range 1 + r.IntN(2) {
				p := policy.Policy{ID: fmt.Sprintf("p%d-%d", l, q), Strategy: strategies[r.IntN(4)], Disabled: r.IntN(8) == 0}
				for j := range r.IntN(5) {
					rl := rule(fmt.Sprint("r", j), conditions[r.IntN(len(conditions))], policy.Effect(1+r.IntN(3)))
					if p.Strategy == policy.HighestPriority {
						rl.Priority = r.IntN(3)
					}
					if rl.Result.Effect != policy.EffectDeny && r.IntN(3) == 0 {
						rl.Result.Obligations = []policy.Obligation{{Type: "approval.require", Parameters: map[string]any{"approvers": "a", "count": r.IntN(2)}}}
					}
					p.Rules = append(p.Rules, rl)
				}
				layer.Policies = append(layer.Policies, p)
			}
			set.Layers = append(set.Layers, layer)
		}
		prog := compile(t, e, set, schema)
		for range 4 {
			in := map[string]any{}
			for name, v := range map[string]any{"a": true, "b": false, "c": true, "n": i % 4, "s": "x"} {
				if (i+len(in))%5 != 0 && r.IntN(4) > 0 {
					in[name] = v
				}
			}
			d1, err1 := prog.Evaluate(t.Context(), in)
			d2, _, err2 := prog.Explain(t.Context(), in)
			if !reflect.DeepEqual(d1, d2) || fmt.Sprint(err1) != fmt.Sprint(err2) {
				t.Fatalf("case %d %v: %+v %v / %+v %v", i, in, d1, err1, d2, err2)
			}
			if err1 == nil {
				compared++
			}
		}
	}
	if compared < 300 {
		t.Fatalf("only %d decisions", compared)
	}
}
