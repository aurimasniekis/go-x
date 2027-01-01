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

// BenchmarkWorstCase is the most expensive single expression the default
// limits accept: a regular expression over every longest string of a full list.
func BenchmarkWorstCase(b *testing.B) {
	p := compile(b, newEngine(b), whenRule(`any(tags, # matches "(a|b)*c(d|e)+$")`), inputSchema(b))
	tags := make([]string, 256) // MaxInputBytes allows no more strings of this length
	for i := range tags {
		tags[i] = strings.Repeat("a", 4000)
	}
	in := input{Tags: tags}
	for b.Loop() {
		if _, err := p.Evaluate(b.Context(), in); err != nil {
			b.Fatal(err)
		}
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
