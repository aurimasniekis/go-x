package policy_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

func benchRules(n int, when string) policy.Set {
	p := policy.Policy{ID: "p"}
	for i := range n {
		p.Rules = append(p.Rules, rule(fmt.Sprint("r", i), when, policy.EffectAllow))
	}
	return grant(p)
}

func BenchmarkEvaluate(b *testing.B) {
	schema := inputSchema(b)
	typed := input{Name: "repo-1", Number: 7, Tags: []string{"a", "b", "c"}, Subject: map[string]any{"team": "a"}}
	dynamic := map[string]any{"name": "repo-1", "number": 7, "tags": []any{"a", "b", "c"}, "subject": map[string]any{"team": "a"}}
	const simple = `name == "repo-1"`
	const complexRule = `number > 1 and any(tags, # == "c") and subject.team == "a" and name matches "^repo-" and (optional ?? "") == ""`
	many := policy.Limits{MaxRules: 1000}
	cases := []struct {
		name   string
		set    policy.Set
		schema *policy.Schema
		input  any
		limits policy.Limits
	}{
		{"simple", benchRules(1, simple), schema, typed, policy.Limits{}},
		{"complex", benchRules(1, complexRule), schema, typed, policy.Limits{}},
		{"dynamic", benchRules(1, simple), policy.Dynamic(), dynamic, policy.Limits{}},
		{"rules1000", benchRules(1000, simple), schema, typed, many},
	}
	for i := range cases {
		c := &cases[i]
		e := newEngine(b, policy.WithLimits(c.limits))
		p := compile(b, e, c.set, c.schema)
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := p.Evaluate(b.Context(), c.input); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(c.name+"/parallel", func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if _, err := p.Evaluate(b.Context(), c.input); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
		b.Run(c.name+"/explain", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := p.Explain(b.Context(), c.input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// worstCase is one of the most expensive shapes the default limits accept.
type worstCase struct {
	name   string
	set    policy.Set
	schema *policy.Schema
	input  any
	fails  bool // the run-time count stops it
}

func worstCases(tb testing.TB) []worstCase {
	tb.Helper()
	many := func(n, length int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = strings.Repeat("a", length)
		}
		return out
	}
	rows := make([]any, 1000)
	for i := range rows {
		rows[i] = []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	}
	long := input{Name: strings.Repeat("a", 4096)}
	ones := make([]any, 1000)
	for i := range ones {
		ones[i] = 1
	}
	short := `"` + strings.Repeat("a", 33) + `" matches "(a?){245}b$"`
	return []worstCase{
		// MaxInputBytes allows no more strings of this length.
		{"regexp over a list", benchRules(1, `any(tags, # matches "(a|b)*c(d|e)+$")`), inputSchema(tb), input{Tags: many(256, 4000)}, false},
		{"large patterns", benchRules(38, `name matches "(a?){100}b$"`), inputSchema(tb), long, false},
		{"largest patterns", benchRules(16, `name matches "(a?){240}b$"`), inputSchema(tb), long, false},
		{"glob over a list", benchRules(1, `any(tags, glob("*aaaaaaaaaaaaab", #))`), inputSchema(tb), input{Tags: many(1000, 1000)}, false},
		{"nodes in a loop", benchRules(100, `any(tags, # == "x" or # == "y" or # == "z")`), inputSchema(tb), input{Tags: many(1000, 8)}, false},
		{"deep equality", benchRules(200, "a == b"), policy.Dynamic(), map[string]any{"a": rows, "b": rows}, true},
		// Short text is where a large program is cheapest to charge.
		{"large pattern on 88 bytes", benchRules(200, strings.TrimSuffix(strings.Repeat(`"`+strings.Repeat("a", 88)+`" matches "(?:(?i:k)?){495}b$" or `, 3), " or ")), inputSchema(tb), input{}, false},
		{"large pattern on short text", benchRules(50, strings.TrimSuffix(strings.Repeat(short+" or ", 28), " or ")), inputSchema(tb), input{}, false},
		{"loop over either list", benchRules(4, "all(a ?? b, "+strings.TrimSuffix(strings.Repeat("# == 1 and ", 120), " and ")+")"), policy.Dynamic(), map[string]any{"a": ones, "b": ones}, false},
		{"max over either value", benchRules(1, "all(a, max(b ?? c) == 1)"), policy.Dynamic(), map[string]any{"a": ones, "c": rows}, true},
	}
}

// BenchmarkWorstCase runs the shapes of worstCases.
func BenchmarkWorstCase(b *testing.B) {
	cases := worstCases(b)
	for i := range cases {
		c := &cases[i]
		b.Run(c.name, func(b *testing.B) {
			p := compile(b, newEngine(b, policy.WithStandardFunctions()), c.set, c.schema)
			for b.Loop() {
				if _, err := p.Evaluate(b.Context(), c.input); (err != nil) != c.fails {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkCompile(b *testing.B) {
	e := newEngine(b)
	schema := requestSchema(b)
	set := grant(repositoryGo())
	for b.Loop() {
		if _, err := e.Compile(b.Context(), set, schema); err != nil {
			b.Fatal(err)
		}
	}
}
