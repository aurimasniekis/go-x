package policy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

// ordinarySchema is a typed input with an untyped corner and bounded lists.
func ordinarySchema(tb testing.TB) *policy.Schema {
	tb.Helper()
	s, err := policy.ParseSchema([]byte(`{"type":"object","fields":{
		"x":{"type":"any","required":true},
		"x2":{"type":"any"},
		"one":{"type":"list","max_items":50,"items":{"type":"string"}},
		"two":{"type":"list","max_items":50,"items":{"type":"string"}},
		"wide":{"type":"list","items":{"type":"string"}},
		"size":{"type":"int"},
		"roles":{"type":"list","required":true,"items":{"type":"string"}},
		"tags":{"type":"list","required":true,"items":{"type":"string"}},
		"owner":{"type":"string"},
		"id":{"type":"string","required":true}
	}}`))
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

// holds says whether a rule with this condition allows the input.
func holds(t *testing.T, when string, schema *policy.Schema, in map[string]any) (bool, error) {
	t.Helper()
	p := compile(t, newEngine(t), whenRule(when), schema)
	d, err := p.Evaluate(t.Context(), in)
	return err == nil && d.Effect == policy.EffectAllow, err
}

// string() of an untyped value costs what one string does, and refuses more.
func TestStringOfUntypedValues(t *testing.T) {
	t.Parallel()
	for _, when := range []string{
		`"user:" + string(x) == "user:5"`, `string(x) contains "5"`, `string(x) matches "^[0-9]+$"`,
		`lower(string(x)) == "5"`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			in := map[string]any{"x": 5, "roles": []string{}, "tags": []string{}, "id": ""}
			if ok, err := holds(t, when, ordinarySchema(t), in); !ok {
				t.Error(err)
			}
			for _, many := range []any{[]any{5}, map[string]any{"a": 5}} {
				in["x"] = many
				if _, err := holds(t, when, ordinarySchema(t), in); !errors.Is(err, policy.ErrIndeterminate) {
					t.Errorf("%v: %v", many, err)
				}
			}
		})
	}
	for _, when := range []string{
		"string(roles) == id", "string([id]) == id", "string([]) == id", "string(params) == id", "string(one ?? two) == id",
	} {
		_, err := newEngine(t).Compile(t.Context(), whenRule(when), ordinarySchema(t))
		if !errors.Is(err, policy.ErrInvalidPolicy) || !strings.Contains(err.Error(), "string() takes a single value") {
			t.Errorf("%s: %v", when, err)
		}
	}
}

// Two lists give a list with the larger of their bounds.
func TestEitherListKeepsABound(t *testing.T) {
	t.Parallel()
	in := map[string]any{"x": 1, "roles": []string{}, "tags": []string{}, "id": "", "one": []string{"a"}}
	for _, when := range []string{
		`any(one ?? [], any(two ?? [], # == "a")) or true`,
		`any([] ?? one, any(two ?? [], # == "a")) or true`,
		`any(one ?? two, any(two ?? one ?? [], # == "a"))`,
		`any((one ?? []) ?? (two ?? []), any(x == 1 ? two ?? [] : [], # == "a")) or true`,
		`any(one ?? ["a", "b"], any([one ?? [], two ?? []][0], # == "a")) or true`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			if ok, err := holds(t, when, ordinarySchema(t), in); !ok {
				t.Error(err)
			}
		})
	}
	comparisons := strings.TrimSuffix(strings.Repeat(`# == "a" and `, 60), " and ")
	for _, when := range []string{
		// The larger bound counts, whichever side it is on.
		"all(one ?? wide, all(one ?? wide, " + comparisons + "))",
		"all(wide ?? one, all(wide ?? one, " + comparisons + "))",
		"all((one ?? []) ?? (wide ?? []), all([] ?? wide, " + comparisons + "))",
		"all([one, wide][1], all([wide, one][0], " + comparisons + "))",
		"all([[], wide][1], all([wide, []][0], " + comparisons + "))",
		// A list and something else bound nothing.
		"all(one ?? x2, all(one ?? x2, " + comparisons + "))",
	} {
		if _, err := newEngine(t).Compile(t.Context(), whenRule(when), ordinarySchema(t)); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("compiled: %.60s %v", when, err)
		}
	}
}

// Both comparisons of a chain use their own copy of the middle operand.
func TestComparisonChains(t *testing.T) {
	t.Parallel()
	in := map[string]any{"x": 1, "roles": []string{"a", "b"}, "tags": []string{}, "id": "", "size": 50}
	tests := map[string]bool{
		"0 < size < 100": true, "0 < size < 10": false, "1 <= len(roles) <= 5": true, "0 < x + 1 < size < 100": true,
		"0 < (size ?? 0) <= size < 100": true, `0 < count(roles, # == "a") < 3`: true, "0 < max(x, size) < 100": true,
		`all(roles, "" < # < "z")`: true, "0 < (0 < size < 100 ? size : 0) < 100": true, "-1 < -x < 1": false,
	}
	for when, want := range tests {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			ok, err := holds(t, when, ordinarySchema(t), in)
			if err != nil || ok != want {
				t.Errorf("%v %v, want %v", ok, err, want)
			}
		})
	}
	absent := map[string]any{"x": 1, "roles": []string{}, "tags": []string{}, "id": ""}
	if _, err := holds(t, "0 < size < 100", ordinarySchema(t), absent); !errors.Is(err, policy.ErrIndeterminate) {
		t.Error(err)
	}
	// Chains inside chains are copies of copies, which the node limit stops.
	nested := "x"
	for range 30 {
		nested = "(0 < " + nested + " < 1 ? 1 : 0)"
	}
	_, err := newEngine(t).Compile(t.Context(), whenRule(nested+" == 1"), ordinarySchema(t))
	if !errors.Is(err, policy.ErrInvalidPolicy) || !strings.Contains(err.Error(), "nodes") {
		t.Error(err)
	}
}

// What the guide says about != and an absent value.
func TestNotEqualAndAbsence(t *testing.T) {
	t.Parallel()
	typed, err := policy.ParseSchema([]byte(`{"type":"object","fields":{
		"resource":{"type":"object","fields":{"owner":{"type":"string"}}},
		"id":{"type":"string","required":true}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"id": "x"}
	if ok, err := holds(t, "resource?.owner != id", policy.Dynamic(), in); !ok {
		t.Error("dynamic:", err)
	}
	if _, err := holds(t, "resource?.owner != id", typed, in); !errors.Is(err, policy.ErrIndeterminate) {
		t.Error("typed:", err)
	}
	for _, schema := range []*policy.Schema{typed, policy.Dynamic()} {
		if ok, err := holds(t, `(resource?.owner ?? "") != id`, schema, in); !ok {
			t.Error("absent counts as different:", err)
		}
		if ok, err := holds(t, "resource?.owner != nil and resource?.owner != id", schema, in); ok || err != nil {
			t.Error("absent does not count:", ok, err)
		}
	}
}
