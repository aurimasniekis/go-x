package policy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

// eitherSchema pairs a bounded or typed value with one that is neither, for
// the operators that yield one of two.
func eitherSchema(tb testing.TB) *policy.Schema {
	tb.Helper()
	s, err := policy.ParseSchema([]byte(`{"type":"object","fields":{
		"a":{"type":"list","required":true,"items":{"type":"int"}},
		"short":{"type":"list","max_items":10,"items":{"type":"int"}},
		"long":{"type":"list","required":true,"items":{"type":"int"}},
		"s":{"type":"string","required":true},
		"b":{"type":"bool","required":true},
		"n":{"type":"any"},
		"o1":{"type":"object","fields":{"x":{"type":"string","required":true}}},
		"o2":{"type":"any","required":true}
	}}`))
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

// Nothing learned from one operand of ??, a conditional or a literal may stand
// for the other.
func TestBoundsAreNotTakenFromOneOperand(t *testing.T) {
	t.Parallel()
	comparisons := strings.TrimSuffix(strings.Repeat("# == 1 and ", 120), " and ")
	tests := map[string]string{
		"loop over ??":           "all(short ?? long, all(short ?? long, " + comparisons + "))",
		"loop over a condition":  "all(b ? short : long, all(b ? short : long, " + comparisons + "))",
		"loop over a literal":    "all([short, long][1], all([short, long][1], " + comparisons + "))",
		"max of two lists":       "all(a, max(short, long) > 0 and max(short, long) > 0)",
		"max over ??":            "all(a, max(short ?? n) == 1 and max(short ?? n) == 1)",
		"text of a structure":    `string(n) matches "x"`,
		"text of a list":         `string(long) contains "x"`,
		"item of a literal":      `all(a, [s + s][0] matches "x")`,
		"pointer to a literal":   `all(a, any([s + s], # matches "x"))`,
		"item of two literals":   `all(a, (b ? [s + s] : [s])[0] matches "x")`,
		"long function argument": "all(a, hostMatches(s + s + s + s, s))",
		"upper case":             `all(a, upper(s) matches "(a?){20}b$")`,
	}
	for name, when := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newEngine(t, policy.WithStandardFunctions()).Compile(t.Context(), whenRule(when), eitherSchema(t))
			if !errors.Is(err, policy.ErrInvalidPolicy) || !strings.Contains(err.Error(), "MaxSteps") {
				t.Fatalf("compiled: %v", err)
			}
		})
	}
}

// What an argument holds is counted although one side of ?? has a scalar type.
func TestEitherSideIsCounted(t *testing.T) {
	t.Parallel()
	rows := make([]any, 900)
	for i := range rows {
		row := make([]any, 70)
		for j := range row {
			row[j] = 1
		}
		rows[i] = row
	}
	in := map[string]any{"a": make([]int, 100), "long": []int{}, "s": "", "b": true, "o2": 1, "n": rows}
	p := compile(t, newEngine(t), whenRule("all(a, max(short ?? n) == 1)"), eitherSchema(t))
	d, err := p.Evaluate(t.Context(), in)
	if !errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil {
		t.Fatalf("%+v, %v", d, err)
	}
}

// An attribute that one side of ?? requires may be absent from the other.
func TestAbsentFromEitherSide(t *testing.T) {
	t.Parallel()
	in := map[string]any{"a": []int{}, "long": []int{}, "s": "", "b": false, "o2": map[string]any{}}
	for _, when := range []string{
		`(o1 ?? o2).x != "blocked"`, `not ((o1 ?? o2).x == "blocked")`,
		`(b ? o1 : o2).x != "blocked"`, `[o1, o2][1].x != "blocked"`, `(o1?.x ?? o2.x) != "blocked"`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			d, err := compile(t, newEngine(t), whenRule(when), eitherSchema(t)).Evaluate(t.Context(), in)
			if !errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil {
				t.Fatalf("%+v, %v", d, err)
			}
		})
	}
}
