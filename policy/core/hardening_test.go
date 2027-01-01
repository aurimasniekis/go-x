package policy_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

// hostileSchema has the shapes of input that make expressions expensive.
func hostileSchema(tb testing.TB) *policy.Schema {
	tb.Helper()
	s, err := policy.ParseSchema([]byte(`{"type":"object","fields":{
		"a":{"type":"list","required":true,"items":{"type":"int"}},
		"words":{"type":"list","required":true,"items":{"type":"string"}},
		"x":{"type":"string","required":true,"max_length":500000},
		"y":{"type":"string","required":true,"max_length":500000},
		"n":{"type":"any"},"m":{"type":"any"}
	}}`))
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

// plainSchema keeps strings at the default length, so that only what the
// expression itself does can refuse it.
func plainSchema(tb testing.TB) *policy.Schema {
	tb.Helper()
	s := hostileSchema(tb)
	s.Fields["x"].MaxLength, s.Fields["y"].MaxLength = 0, 0
	return s
}

// A regular expression is charged by its program size and the text, and a
// loop by everything in it.
func TestHostileExpressionsDoNotCompile(t *testing.T) {
	t.Parallel()
	body := strings.TrimSuffix(strings.Repeat("# == 1 and ", 20), " and ")
	// These scan text, and use strings of the default length.
	plain := map[string]bool{
		"large pattern": true, "large alternation": true, "large pattern, no loop": true,
		"medium pattern in a loop": true, "long glob pattern": true, "glob of unknown pattern": true,
		"large pattern, short text": true,
	}
	short := `"` + strings.Repeat("a", 33) + `" matches "(a?){245}b$"`
	tests := map[string]string{
		"large pattern":             `none(words, # matches "(a?){1000}b$")`,
		"large alternation":         `none(words, # matches "(a|a?){900}b")`,
		"large pattern, no loop":    `x matches "(a?){1000}b$"`,
		"medium pattern in a loop":  `none(words, # matches "(a?){300}b$")`,
		"comparisons in a loop":     "all(a, all(a, " + body + "))",
		"arithmetic in a loop":      "all(a, all(a, 0" + strings.Repeat("+1", 40) + " > 0))",
		"long strings in a loop":    "all(a, all(a, x != y))",
		"long strings ordered":      "all(a, all(a, x < y))",
		"long prefixes":             "all(a, all(a, x startsWith y))",
		"long suffixes":             "all(a, all(a, hasSuffix(x, y)))",
		"long glob pattern":         `any(words, glob("a*aaaaaaaaaaaaaaaaaaaaaaaaaaaaaab", #))`,
		"glob of unknown pattern":   `any(words, glob(x, #))`,
		"large pattern, short text": "none(a, " + strings.TrimSuffix(strings.Repeat(short+" or ", 28), " or ") + ")",
	}
	for name, when := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			schema := hostileSchema(t)
			if plain[name] {
				schema = plainSchema(t)
			}
			_, err := newEngine(t, policy.WithStandardFunctions()).Compile(t.Context(), whenRule(when), schema)
			if !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Fatalf("compiled: %v", err)
			}
		})
	}
}

func TestCostErrorSaysWhatToDo(t *testing.T) {
	t.Parallel()
	_, err := newEngine(t).Compile(t.Context(), whenRule("all(a, all(a, # == 1))"), hostileSchema(t))
	if err == nil {
		t.Fatal("compiled")
	}
	for _, want := range []string{"3002002 steps", "Limits.MaxSteps (2000000)", "Schema.MaxItems", "Limits.MaxItems", "raise"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err, want)
		}
	}
}

// Either way out works: a shorter list, or a larger budget.
func TestNestedLoopsByChoice(t *testing.T) {
	t.Parallel()
	const when = "all(a, all(a, # == 1))"
	compile(t, newEngine(t, policy.WithLimits(policy.Limits{MaxSteps: 4_000_000})), whenRule(when), hostileSchema(t))

	type in struct {
		A []int `json:"a" policy:"items=100"`
	}
	schema, err := policy.SchemaOf[in]()
	if err != nil {
		t.Fatal(err)
	}
	p := compile(t, newEngine(t), whenRule(when), schema)
	if _, err := p.Evaluate(t.Context(), in{A: make([]int, 100)}); err != nil {
		t.Error(err)
	}
	if _, err := p.Evaluate(t.Context(), in{A: make([]int, 101)}); !errors.Is(err, policy.ErrInvalidInput) {
		t.Error(err)
	}
}

// What the schema cannot bound is counted while it runs.
func TestDeepValuesAreCountedAtRunTime(t *testing.T) {
	t.Parallel()
	nested := func(rows, columns int) []any {
		out := make([]any, rows)
		for i := range out {
			row := make([]any, columns)
			for j := range row {
				row[j] = 1
			}
			out[i] = row
		}
		return out
	}
	tests := map[string]string{
		"equal":     "all(a, n == m)",
		"not equal": "none(a, n != m)",
		"in":        "all(a, n in [m])",
		"max":       "all(a, max(n) == 1)",
		"function":  "all(a, size(n) > 0)",
	}
	e := newEngine(t, policy.WithFunction("size", func(v []any) int { return len(v) }, "counts"))
	in := func(rows int) map[string]any {
		return map[string]any{"a": make([]int, 1000), "n": nested(rows, 100), "m": nested(rows, 100)}
	}
	for name, when := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			schema, err := policy.ParseSchema([]byte(`{"type":"object","fields":{
				"a":{"type":"list","required":true,"items":{"type":"int"}},
				"n":{"type":"any"},"m":{"type":"any"}}}`))
			if err != nil {
				t.Fatal(err)
			}
			p := compile(t, e, whenRule(when), schema)
			if _, err := p.Evaluate(t.Context(), in(1)); err != nil {
				t.Errorf("small values: %v", err)
			}
			d, err := p.Evaluate(t.Context(), in(50))
			if !errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil {
				t.Errorf("large values: %+v, %v", d, err)
			}
		})
	}
}

// Deep equality keeps the library's meaning.
func TestEquality(t *testing.T) {
	t.Parallel()
	in := map[string]any{
		"l": []any{1, []any{"a"}}, "same": []any{1.0, []any{"a"}}, "other": []any{1, []any{"b"}},
		"short": []any{1}, "m": map[string]any{"k": 1}, "m2": map[string]any{"k": 1},
		"m3": map[string]any{"k": 1.0}, "m4": map[string]any{"j": 1}, "s": "a", "empty": []any{},
	}
	tests := map[string]bool{
		"l == same": true, "l != same": false, "l == other": false, "l == short": false, "l == m": false,
		"m == m2": true, "m == m3": false, "m == m4": false, "m == l": false, "s == s": true,
		`["a"] in l`: true, "s in l": false, `"a" in l[1]`: true, "l in [other, same]": true, "s in empty": false,
		"m in [m2]": true, "s in m": false, "l == nil": false, "nil != l": true,
	}
	for when, want := range tests {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			d, err := compile(t, newEngine(t), whenRule(when), policy.Dynamic()).Evaluate(t.Context(), in)
			if err != nil || (d.Effect == policy.EffectAllow) != want {
				t.Fatalf("%v %v, want %v", d.Effect, err, want)
			}
		})
	}
}

// A condition written without a value must not become "always".
func TestBlankConditionsRefused(t *testing.T) {
	t.Parallel()
	yaml := func(member string) []byte {
		return []byte("apiVersion: policy/v1\nid: p\nrules:\n  - id: a\n    " + member + "\n    result: {effect: allow}\n")
	}
	for _, member := range []string{"when:", "when: null", "when: `", `when: ""`, "disabled: null", "description:", "priority: `"} {
		if _, err := policy.ParseYAML(yaml(member)); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("YAML %s: %v", member, err)
		}
	}
	for _, doc := range []string{
		`{"apiVersion":"policy/v1","id":"p","rules":[{"id":"a","when":null,"result":{"effect":"allow"}}]}`,
		`{"apiVersion":"policy/v1","id":"p","rules":[{"id":"a","when":"","result":{"effect":"allow"}}]}`,
		`{"apiVersion":"policy/v1","id":"p","default":null}`,
		`{"apiVersion":"policy/v1","id":"p","params":{"list":[null]}}`,
		"null",
	} {
		if _, err := policy.ParseJSON([]byte(doc)); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("JSON %s: %v", doc, err)
		}
	}
	// Leaving it out still means always, and a parameter may be called "when".
	p, err := policy.ParseYAML(yaml("description: always"))
	if err != nil || p.Rules[0].When != "" {
		t.Fatal(err)
	}
	if _, err := policy.ParseJSON([]byte(`{"apiVersion":"policy/v1","id":"p","params":{"when":""}}`)); err != nil {
		t.Fatal(err)
	}
}

// Numbers that would wrap or be platform-defined fail the rule instead.
func TestNumbersOutOfRange(t *testing.T) {
	t.Parallel()
	schema, err := policy.ParseSchema([]byte(`{"type":"object","fields":{
		"f":{"type":"float","required":true},"i":{"type":"int","required":true},
		"low":{"type":"int","required":true},"s":{"type":"string","required":true},"u":{"type":"any"}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"f": 1e19, "i": math.MaxInt, "low": math.MinInt, "s": "NaN", "u": math.MaxInt}
	for _, when := range []string{
		"int(f) > 100", "int(-f) < 0", "int(s) > 0", "float(s) > 100", `float("+Inf") > 1`,
		"i + 1 > 100", "u + 1 > 100", "i * 2 > 100", "low * -1 > 0", "low - 1 < 0", "-low > 0", "-u - 2 < 0",
		"abs(low) > 0", `duration("2540400h") * 2 > duration("1s")`, `duration("2540400h") + duration("2540400h") > duration("1s")`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			p := compile(t, newEngine(t), whenRule(when), schema)
			d, err := p.Evaluate(t.Context(), in)
			if !errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil {
				t.Fatalf("%+v %v", d, err)
			}
		})
	}
	for _, when := range []string{
		"int(2.9) == 2", `int("7") == 7`, "int(i) == i", `float("1.5") == 1.5`, "float(low) < 0", "i - 1 < i", "low + i == -1",
		"i * 0 == 0", "-i < 0", "abs(-i) == i", "abs(low + 1) == i", "abs(-1.5) == 1.5", "-f < 0", "f * 2 > f", "f + 1 > 0",
		`now - duration("1h") < now`, `duration("1h") * 2 == duration("2h")`, `now + duration("1s") > now`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			p := compile(t, newEngine(t), whenRule(when), schema)
			if d, err := p.Evaluate(t.Context(), in); err != nil || d.Effect != policy.EffectAllow {
				t.Fatalf("%+v %v", d, err)
			}
		})
	}
}

// Nothing absent answers a test with false, so negation cannot turn it into
// true.
func TestNothingIsNotAnswered(t *testing.T) {
	t.Parallel()
	in := map[string]any{"id": "x", "r": map[string]any{}, "list": []any{}, "b": true}
	e := newEngine(t, policy.WithStandardFunctions())
	for _, when := range []string{
		`not (r?.s contains "x")`, "not (id contains r?.s)", `not (r?.s matches "x")`, `not (r?.s startsWith "x")`,
		"not (id endsWith r?.s)", `not hasPrefix(r?.s, "x")`, "not hasSuffix(id, r?.s)", "not (id in r?.blocked)",
		"not (r?.s in list)", `string(r?.s) != "q"`, "max([]) != 3", "min(list) != 3", "max(r?.n) != 3",
		`not (nil in list)`, "not (id in [r?.s])", `string([r?.s]) != "q"`, `string([[r?.s]]) != "q"`,
		"not (id in [r?.s, id + id])", "not (r?.s in [id])", "count([1], r?.s) == 0", "not one([1], r?.s)",
		`string(b ? r?.s : id) != "q"`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			d, err := compile(t, e, whenRule(when), policy.Dynamic()).Evaluate(t.Context(), in)
			if !errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil {
				t.Fatalf("%+v %v", d, err)
			}
		})
	}
	// Equality with nil and an explicit default stay.
	for _, when := range []string{"r?.s == nil", `(r?.s ?? "none") startsWith "no"`} {
		d, err := compile(t, e, whenRule(when), policy.Dynamic()).Evaluate(t.Context(), in)
		if err != nil || d.Effect != policy.EffectAllow {
			t.Errorf("%s: %+v %v", when, d, err)
		}
	}
}

func TestMappedPrefixIsAnError(t *testing.T) {
	t.Parallel()
	p := compile(t, newEngine(t, policy.WithStandardFunctions()),
		whenRule(`cidrContains("::ffff:10.0.0.0/104", "10.1.2.3")`), policy.Dynamic())
	if _, err := p.Evaluate(t.Context(), map[string]any{}); !errors.Is(err, policy.ErrIndeterminate) {
		t.Fatal(err)
	}
}

// A fixed clock gives the same trace every time.
func TestTraceTimesUseTheClock(t *testing.T) {
	t.Parallel()
	e := newEngine(t, policy.WithClock(func() time.Time { return time.Unix(0, 0) }))
	p := compile(t, e, whenRule("true"), policy.Dynamic())
	_, trace, err := p.Explain(t.Context(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if r := trace.Layers[0].Policies[0].Rules[0]; r.Nanos != 0 || trace.Nanos != 0 {
		t.Fatalf("rule %d, trace %d", r.Nanos, trace.Nanos)
	}
}

type secrets struct {
	Token string `json:"token"`
	deeper
}

type deeper struct {
	Key string `json:"key"`
}

func TestSensitiveEmbedded(t *testing.T) {
	t.Parallel()
	type in struct {
		secrets `policy:"sensitive"`
		ID      string            `json:"id"`
		Labels  map[string]string `json:"labels" policy:"max=10000"`
	}
	schema, err := policy.SchemaOf[in]()
	if err != nil {
		t.Fatal(err)
	}
	p := compile(t, newEngine(t), whenRule("token != id and key != id"), schema)
	input := in{ID: "x", Labels: map[string]string{"k": strings.Repeat("a", 5000)}}
	input.Token, input.Key = "hunter2", "hunter3"
	_, trace, err := p.Explain(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if text := trace.Text(); strings.Contains(text, "hunter") || strings.Count(text, policy.Redacted) != 2 {
		t.Error(text)
	}

	type tagged struct {
		secrets `policy:"optional"`
	}
	if _, err := policy.SchemaOf[tagged](); !errors.Is(err, policy.ErrInvalidSchema) {
		t.Error(err)
	}
}

func TestItemsBound(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		`{"type":"string","max_items":1}`, `{"type":"list","max_items":-1}`,
	} {
		if _, err := policy.ParseSchema([]byte(bad)); !errors.Is(err, policy.ErrInvalidSchema) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	type notList struct {
		S string `json:"s" policy:"items=2"`
	}
	type noNumber struct {
		L []int `json:"l" policy:"items=x"`
	}
	if _, err := policy.SchemaOf[notList](); !errors.Is(err, policy.ErrInvalidSchema) {
		t.Error(err)
	}
	if _, err := policy.SchemaOf[noNumber](); !errors.Is(err, policy.ErrInvalidSchema) {
		t.Error(err)
	}
}
