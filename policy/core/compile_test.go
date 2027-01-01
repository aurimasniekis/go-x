package policy_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

type input struct {
	Subject  map[string]any `json:"subject"`
	Name     string         `json:"name"`
	Tags     []string       `json:"tags"`
	Created  time.Time      `json:"created"`
	Number   int            `json:"number"`
	Optional *string        `json:"optional"`
}

func inputSchema(tb testing.TB) *policy.Schema {
	tb.Helper()
	s, err := policy.SchemaOf[input]()
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

func TestExpressionsRefused(t *testing.T) {
	t.Parallel()
	tests := map[string]string{ // expression: part of the message
		"created.Year() == 1":                            "method",
		"created.Year == 1":                              "no members",
		"created?.Year == 1":                             "no members",
		"(now - created).Hours == 1":                     "no members",
		"duration(\"1h\").Hours == 1":                    "no members",
		"subject.user.Delete()":                          "method",
		"name.Foo == 1":                                  "no members",
		"$env.name == \"a\"":                             "$env",
		"__root.name == \"a\"":                           "__root",
		"__member(subject, \"a\", \"a\") == 1":           "not available",
		"number in 1..10":                                "range",
		"len(1..1000000000) > 0":                         "range",
		"name matches name":                              "literal",
		"name matches \"(\"":                             "missing closing",
		"len(split(name, \",\")) > 0":                    "split",
		"len(repeat(name, 100)) > 0":                     "repeat",
		"len(concat(tags, tags)) > 0":                    "concat",
		"len(flatten(tags)) > 0":                         "flatten",
		"len(map(tags, #)) > 0":                          "map",
		"len(filter(tags, true)) > 0":                    "filter",
		"fromJSON(name) == 1":                            "fromJSON",
		"reduce(tags, #acc + #, \"\") == name":           "reduce",
		"now() > created":                                "",
		"type(name) == \"string\"":                       "type",
		"timezone(\"Local\") != nil":                     "timezone",
		"date(name, \"2006\", \"x\") > now":              "argument",
		"let x = name; x == \"a\"":                       "let",
		"name; true":                                     "sequences",
		"name[0:1] == \"a\"":                             "slices",
		"{a: 1}.a == 1":                                  "map literals",
		"(now - created)?.Hours == nil":                  "no members",
		"tags.foo == 1":                                  "index",
		"naem == \"a\"":                                  "unknown name",
		"subject.x == 1 and other":                       "unknown name",
		"name == 1":                                      "mismatched",
		"number + name == \"a\"":                         "mismatched",
		"name":                                           "not bool",
		"any(tags, any(tags, any(tags, # == name)))":     "deeper",
		"len(" + strings.Repeat(" ", 4096) + "\"\") > 0": "limit",
		strings.Repeat("!", 600) + "true":                "nodes",
		"tags[name] == \"a\"":                            "",
		"params.nope == 1":                               "nope",
		"#index == 1":                                    "",
	}
	for source, want := range tests {
		t.Run(source[:min(len(source), 60)], func(t *testing.T) {
			t.Parallel()
			_, err := newEngine(t).Compile(t.Context(), whenRule(source), inputSchema(t))
			var ce *policy.CompileError
			if !errors.As(err, &ce) || !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Fatalf("%s compiled: %v", source, err)
			}
			if ce.Policy != "p" || ce.Rule != "r" || ce.Field != "when" || !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		})
	}
}

// No method of any value is reachable through a value of unknown type.
func TestNoMethodsOnDynamicValues(t *testing.T) {
	t.Parallel()
	in := map[string]any{"at": time.Unix(0, 0), "list": []any{1}}
	for _, source := range []string{"at.Year == 1", "at?.Year == nil", "at?.Location?.String == nil", "[at][0].Unix == 0", "list.Len == 0"} {
		p := compile(t, newEngine(t), whenRule(source), policy.Dynamic())
		d, err := p.Evaluate(t.Context(), in)
		if !errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil {
			t.Errorf("%s: %+v, %v", source, d, err)
		}
	}
}

func TestExpressions(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	text := "x"
	in := input{
		Subject: map[string]any{"team": "a", "roles": []any{"admin"}, "nested": map[string]any{"n": 2}, "null": nil},
		Name:    "repo-1", Tags: []string{"a", "b"}, Created: now.Add(-48 * time.Hour), Number: 7, Optional: &text,
	}
	tests := []struct {
		source string
		want   bool
		fails  bool
	}{
		{source: `name matches "^repo-[0-9]+$" and name startsWith "repo" and name endsWith "1" and name contains "po"`, want: true},
		{source: `"a" in tags and any(tags, # == "b") and all(tags, len(#) == 1) and none(tags, # == "c")`, want: true},
		{source: `one(tags, # == "a") and count(tags, true) == 2 and len(tags) == 2 and tags[0] == "a" and tags[-1] == "b"`, want: true},
		{source: `now - created > duration("24h") and date("2030-01-10") < now and created < now`, want: true},
		{source: `upper(name) == "REPO-1" and lower("A") == "a" and trim(" a ") == "a" and hasPrefix(name, "r") and hasSuffix(name, "1")`, want: true},
		{source: `abs(-number) == 7 and min(number, 1) == 1 and max(number, 1) == 7 and int("3") + 1 == 4 and float("1.5") > 1 and string(number) == "7"`, want: true},
		{source: `number % 2 == 1 and number * 2 == 14 and number / 2 == 3.5 and 2 ** 3 == 8 and -number < 0`, want: true},
		{source: `(number > 1 ? name : "") != "" and [1, 2][1] == 2 and name + "!" == "repo-1!"`, want: true},
		{source: `subject.team == "a" and subject.nested.n == 2 and "admin" in subject.roles and subject["team"] == "a"`, want: true},
		{source: `any(subject.roles, # == "admin") and subject.roles[0] == "admin" and "team" in subject`, want: true},
		{source: `optional == "x"`, want: true},
		// A missing attribute is an error, never a value.
		{source: `subject.missing == 1`, fails: true},
		{source: `subject.missing != 1`, fails: true},
		{source: `subject.missing > 1`, fails: true},
		{source: `subject.null != 1`, fails: true},
		{source: `subject.nested.missing != 1`, fails: true},
		{source: `subject.missing.deeper != 1`, fails: true},
		{source: `subject.roles[5] != "x"`, fails: true},
		{source: `subject.team.x != 1`, fails: true},
		// Unless the expression says what absence means.
		{source: `(subject?.missing ?? 0) == 1`},
		{source: `(subject?.missing ?? 0) == 0`, want: true},
		{source: `(subject.missing?.deeper ?? "d") == "d"`, fails: true},
		{source: `(subject?.missing?.deeper ?? "d") == "d"`, want: true},
		{source: `(subject?.nested?.n ?? 0) == 2`, want: true},
		{source: `(subject?.missing?.deeper.more ?? 1) == 1`, want: true},
		{source: `(subject?.nested.missing ?? 1) == 1`, fails: true},
	}
	e := newEngine(t)
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			t.Parallel()
			p := compile(t, e, whenRule(tt.source), inputSchema(t))
			d, err := p.Evaluate(t.Context(), in, policy.At(now))
			if tt.fails {
				var ee *policy.EvalError
				if !errors.As(err, &ee) || d.Permit() == nil {
					t.Fatalf("%+v, %v", d, err)
				}
				return
			}
			want := policy.EffectDeny
			if tt.want {
				want = policy.EffectAllow
			}
			if err != nil || d.Effect != want {
				t.Fatalf("%s, %v", d.Effect, err)
			}
		})
	}
}

func TestMissingOptional(t *testing.T) {
	t.Parallel()
	type in struct {
		Region *string `json:"region"`
		Owner  *struct {
			ID   *string `json:"id"`
			Name string  `json:"name"`
		} `json:"owner"`
	}
	schema, err := policy.SchemaOf[in]()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		source    string
		missing   string
		wantAllow bool
	}{
		{source: `region != "eu"`, missing: "region"},
		{source: `(region ?? "us") != "eu"`, wantAllow: true},
		{source: `owner.id != "a"`, missing: "owner"},
		{source: `owner?.name == nil`, wantAllow: true},
		{source: `(owner?.id ?? "none") == "none"`, wantAllow: true},
	}
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			t.Parallel()
			d, err := compile(t, newEngine(t), whenRule(tt.source), schema).Evaluate(t.Context(), in{})
			if tt.missing != "" {
				var ee *policy.EvalError
				if !errors.Is(err, policy.ErrMissingAttribute) || !errors.As(err, &ee) || ee.Attribute != tt.missing || ee.Line != 1 {
					t.Fatalf("%v", err)
				}
				return
			}
			if err != nil || (d.Effect == policy.EffectAllow) != tt.wantAllow {
				t.Fatalf("%s, %v", d.Effect, err)
			}
		})
	}
}

func TestDynamicMisspelling(t *testing.T) {
	t.Parallel()
	p := compile(t, newEngine(t), whenRule(`naem != "x"`), policy.Dynamic())
	if _, err := p.Evaluate(t.Context(), map[string]any{"name": "x"}); !errors.Is(err, policy.ErrMissingAttribute) {
		t.Fatal(err)
	}
}

func TestCompileRefuses(t *testing.T) {
	t.Parallel()
	allow := policy.RuleResult{Effect: policy.EffectAllow}
	obliged := func(o ...policy.Obligation) policy.RuleResult {
		return policy.RuleResult{Effect: policy.EffectAllow, Obligations: o}
	}
	typed := func(typ string, params map[string]any, compute map[string]string) policy.RuleResult {
		return policy.RuleResult{Type: typ, Parameters: params, Compute: compute}
	}
	one := func(r policy.RuleResult) policy.Set {
		return grant(policy.Policy{ID: "p", Strategy: policy.FirstApplicable, Rules: []policy.Rule{{ID: "r", Result: r}}})
	}
	good := policy.Policy{ID: "p", Rules: []policy.Rule{{ID: "r", Result: allow}}}
	change := func(f func(*policy.Policy)) policy.Set {
		p := good
		p.Rules = append([]policy.Rule{}, good.Rules...)
		f(&p)
		return grant(p)
	}
	schedule := map[string]any{"pool": "a", "max_hours": 1}
	tests := map[string]policy.Set{
		"unregistered obligation": one(obliged(policy.Obligation{Type: "mfa"})),
		"unregistered advice":     one(policy.RuleResult{Effect: policy.EffectAllow, Advice: []policy.Obligation{{Type: "mfa"}}}),
		"obligation parameters":   one(obliged(policy.Obligation{Type: "credential.use"})),
		"obligation extra":        one(obliged(policy.Obligation{Type: "log", Parameters: map[string]any{"a": 1}})),
		"null parameter":          one(obliged(policy.Obligation{Type: "log", Parameters: map[string]any{"a": nil}})),
		"deny with obligation":    one(policy.RuleResult{Effect: policy.EffectDeny, Obligations: []policy.Obligation{{Type: "log"}}}),
		"effect and type":         one(policy.RuleResult{Effect: policy.EffectAllow, Type: "route"}),
		"neither":                 one(policy.RuleResult{Reason: "x"}),
		"unknown effect":          one(policy.RuleResult{Effect: 9}),
		"typed with obligation":   one(policy.RuleResult{Type: "route", Obligations: []policy.Obligation{{Type: "log"}}}),
		"unregistered type":       one(typed("other", nil, nil)),
		"missing parameter":       one(typed("schedule", map[string]any{"pool": "a"}, nil)),
		"wrong parameter":         one(typed("schedule", map[string]any{"pool": 1, "max_hours": 1}, nil)),
		"unknown parameter":       one(typed("schedule", map[string]any{"pool": "a", "max_hours": 1, "x": 1}, nil)),
		"unknown computed":        one(typed("schedule", schedule, map[string]string{"x": "1"})),
		"literal and computed":    one(typed("schedule", schedule, map[string]string{"pool": "name"})),
		"bad computed":            one(typed("schedule", map[string]any{"pool": "a"}, map[string]string{"max_hours": "("})),
		"bad default":             change(func(p *policy.Policy) { p.Default = &policy.RuleResult{Reason: "x"} }),
		"mixed default": change(func(p *policy.Policy) {
			p.Default = &policy.RuleResult{Type: "route", Parameters: map[string]any{"to": "a"}}
		}),
		"mixed policies":   grant(good, policy.Policy{ID: "q", Strategy: policy.CollectAll, Rules: []policy.Rule{{ID: "r", Result: typed("schedule", schedule, nil)}}}),
		"typed strategy":   grant(policy.Policy{ID: "p", Rules: []policy.Rule{{ID: "r", Result: typed("schedule", schedule, nil)}}}),
		"collect effects":  change(func(p *policy.Policy) { p.Strategy = policy.CollectAll }),
		"unknown strategy": change(func(p *policy.Policy) { p.Strategy = "any" }),
		"priority":         change(func(p *policy.Policy) { p.Rules[0].Priority = 1 }),
		"policy id":        change(func(p *policy.Policy) { p.ID = "A" }),
		"long id":          change(func(p *policy.Policy) { p.ID = strings.Repeat("a", 129) }),
		"rule id":          change(func(p *policy.Policy) { p.Rules[0].ID = "" }),
		"duplicate rule":   change(func(p *policy.Policy) { p.Rules = append(p.Rules, p.Rules[0]) }),
		"duplicate policy": grant(good, good),
		"apiVersion":       change(func(p *policy.Policy) { p.APIVersion = "v0" }),
		"large parameter":  change(func(p *policy.Policy) { p.Params = map[string]any{"a": 1 << 60} }),
		"disabled rule is checked": change(func(p *policy.Policy) {
			p.Rules[0].Disabled, p.Rules[0].When = true, "nope"
		}),
		"disabled policy is checked": change(func(p *policy.Policy) { p.Disabled, p.Rules[0].When = true, "nope" }),
		"layer name":                 {Layers: []policy.Layer{{Mode: policy.Grant}}},
		"layer mode":                 {Layers: []policy.Layer{{Name: "a"}}},
		"duplicate layer":            {Layers: []policy.Layer{{Name: "a", Mode: policy.Grant}, {Name: "a", Mode: policy.Guard}}},
		"typed with two layers": {Layers: []policy.Layer{
			{Name: "a", Mode: policy.Grant, Policies: []policy.Policy{{ID: "p", Strategy: policy.CollectAll, Rules: []policy.Rule{{ID: "r", Result: typed("schedule", schedule, nil)}}}}},
			{Name: "b", Mode: policy.Guard},
		}},
	}
	for name, set := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := newEngine(t).Compile(t.Context(), set, inputSchema(t)); !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Errorf("error %v", err)
			}
		})
	}
}

func TestCompileArguments(t *testing.T) {
	t.Parallel()
	e := newEngine(t)
	for name, schema := range map[string]*policy.Schema{
		"nil":      nil,
		"a list":   {Type: policy.TypeList},
		"reserved": flags("now"),
		"keyword":  flags("in"),
		"dunder":   flags("__a"),
		"dash":     flags("a-b"),
		"type":     {Type: "x"},
	} {
		if _, err := e.Compile(t.Context(), policy.Set{}, schema); !errors.Is(err, policy.ErrInvalidSchema) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.Compile(ctx, whenRule("true"), flags()); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	set := grant(policy.Policy{ID: "p", Params: map[string]any{"max": 1}, Rules: []policy.Rule{rule("r", "params.max > 5", policy.EffectAllow)}})
	for name, opt := range map[string]policy.CompileOption{
		"unknown policy":    policy.WithParams("q", map[string]any{"max": 2}),
		"undeclared":        policy.WithParams("p", map[string]any{"min": 2}),
		"unencodable value": policy.WithParams("p", map[string]any{"max": func() {}}),
		"null":              policy.WithParams("p", map[string]any{"max": nil}),
	} {
		if _, err := e.Compile(t.Context(), set, flags(), opt); !errors.Is(err, policy.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	plain, err := e.Compile(t.Context(), set, flags())
	if err != nil {
		t.Fatal(err)
	}
	over, err := e.Compile(t.Context(), set, flags(), policy.WithParams("p", map[string]any{"max": 10}))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Revision() == over.Revision() {
		t.Error("an override does not change the revision")
	}
	for p, want := range map[*policy.Program]policy.Effect{plain: policy.EffectDeny, over: policy.EffectAllow} {
		d, err := p.Evaluate(t.Context(), map[string]any{})
		if err != nil || d.Effect != want {
			t.Errorf("%s, %v", d.Effect, err)
		}
	}
	// Later changes to the caller's values have no effect.
	set.Layers[0].Policies[0].Params["max"] = 100
	set.Layers[0].Policies[0].Rules[0].When = "false"
	if d, err := over.Evaluate(t.Context(), map[string]any{}); err != nil || d.Effect != policy.EffectAllow {
		t.Errorf("%s, %v", d.Effect, err)
	}
}
