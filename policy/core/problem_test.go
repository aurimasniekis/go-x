package policy_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/policy/core"
)

// compileProblems parses one policy under the name "p" and compiles it.
func compileProblems(t *testing.T, source string) []policy.Problem {
	t.Helper()
	parse := policy.ParseYAMLSource
	if strings.HasPrefix(source, "{") {
		parse = policy.ParseJSONSource
	}
	p, src, err := parse("p", []byte(source))
	if err != nil {
		return policy.Problems(err)
	}
	e, err := policy.New()
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Compile(t.Context(), oneLayer(p), policy.Dynamic())
	return policy.Problems(err, nil, src)
}

func oneLayer(p ...policy.Policy) policy.Set {
	return policy.Set{Layers: []policy.Layer{{Name: "main", Mode: policy.Grant, Policies: p}}}
}

// places writes each problem as "line:column path", with a ~ before a position
// within an expression.
func places(problems []policy.Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		mark := ""
		if p.InExpression {
			mark = "~"
		}
		out[i] = mark + strconv.Itoa(p.Line) + ":" + strconv.Itoa(p.Column) + " " + p.Path
	}
	return out
}

func TestProblemPositions(t *testing.T) {
	t.Parallel()
	const head = "apiVersion: policy/v1\nid: a\n"
	const allow = "    result: {effect: allow}\n"
	for _, tt := range []struct {
		name, source string
		want         []string
	}{
		{
			"YAML with two compile problems",
			head + "rules:\n  - id: one\n    when: role ==\n" + allow + "  - id: two\n    when: nope()\n" + allow,
			[]string{"5:17 /rules/0/when", "8:11 /rules/1/when"},
		},
		{
			"YAML with two parse problems",
			head + "extra: 1\nrules:\n  - id: one\n    when: 7\n" + allow,
			[]string{"3:1 /extra", "6:11 /rules/0/when"},
		},
		{
			"JSON with two compile problems",
			"{\"apiVersion\": \"policy/v1\", \"id\": \"a\", \"rules\": [\n" +
				"  {\"id\": \"one\", \"when\": \"nope()\", \"result\": {\"effect\": \"allow\"}},\n" +
				"  {\"id\": \"two\", \"when\": \"\\\"é日\\\" == nope()\", \"result\": {\"effect\": \"allow\"}}]}",
			[]string{"2:26 /rules/0/when", "3:36 /rules/1/when"},
		},
		{
			"JSON with two parse problems",
			"{\"apiVersion\": \"policy/v2\",\n \"id\": \"é\", \"rules\": {}}",
			[]string{"1:16 /apiVersion", "2:22 /rules"},
		},
		{
			"deep in a literal block",
			head + "rules:\n  - id: one\n    when: |\n      true and\n        true and\n      \"é日本\" == nope()\n" + allow,
			[]string{"8:16 /rules/0/when"},
		},
		{
			"deep in a folded block",
			head + "rules:\n  - id: one\n    when: >-\n      true and\n      true and\n      \"é日本\" == nope()\n" + allow,
			[]string{"8:16 /rules/0/when"},
		},
		{
			"multi-byte before, in a flow mapping",
			head + "rules: [{id: one, description: 日本語, when: \"'é' == nope()\", result: {effect: allow}}]\n",
			[]string{"3:51 /rules/0/when"},
		},
		{
			"every field",
			head + "params: {n: .nan}\n",
			[]string{"3:13 /params/n"},
		},
		{
			"header",
			head + "strategy: sideways\n",
			[]string{"3:11 /strategy"},
		},
		{
			"missing and empty members",
			"apiVersion: policy/v1\nrules:\n  - when: ''\n    result: {effect: maybe}\n",
			[]string{"3:5 /rules/0/when", "4:22 /rules/0/result/effect", "3:5 /rules/0", "1:1 "},
		},
		{"null", head + "name: null\n", []string{"3:1 /name"}},
		{"not YAML", head + "name: 'x\n", []string{"3:0 "}},
		{
			"results and obligations",
			head + "rules:\n- id: one\n  result: {effect: allow, obligations: [{type: x}]}\n- id: one\n  priority: 1\n  result: {}\n" +
				"default: {effect: deny, type: t}\n",
			[]string{"5:41 /rules/0/result/obligations/0", "6:7 /rules/1/id", "8:11 /rules/1/result", "9:10 /default"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := compileProblems(t, tt.source)
			if !slices.Equal(places(got), tt.want) {
				t.Errorf("got %q\n%+v", places(got), got)
			}
			for _, p := range got {
				if p.Document != "p" || p.Message == "" || strings.ContainsAny(p.Message, "\n\r") {
					t.Errorf("%+v", p)
				}
			}
		})
	}
}

// The position of a policy built in Go, or changed after parsing, is only known
// within its expression.
func TestProblemsWithoutSource(t *testing.T) {
	t.Parallel()
	p, src, err := policy.ParseYAMLSource("p", []byte("apiVersion: policy/v1\nid: a\nrules: [{id: r, result: {effect: allow}}]\n"))
	if err != nil || src.Name() != "p" {
		t.Fatal(err)
	}
	p.Rules[0].When = "true and\n  nope()"
	e, err := policy.New()
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Compile(t.Context(), oneLayer(p), policy.Dynamic())
	got := policy.Problems(err, src)
	if !slices.Equal(places(got), []string{"~2:3 /rules/0/when"}) || got[0].Document != "" ||
		got[0].Layer != "main" || got[0].Policy != "a" || got[0].Rule != "r" {
		t.Errorf("%q %+v", places(got), got)
	}
}

func TestProblemsOfSets(t *testing.T) {
	t.Parallel()
	e, err := policy.New()
	if err != nil {
		t.Fatal(err)
	}
	set := policy.Set{Layers: []policy.Layer{
		{Name: "Bad", Mode: policy.Grant},
		{Name: "main", Mode: "other", Policies: []policy.Policy{{ID: "a"}, {ID: "a"}, {ID: "B"}}},
	}}
	_, err = e.Compile(t.Context(), set, policy.Dynamic())
	want := []string{"0:0 /layers/0/name", "0:0 /layers/1/mode", "0:0 /id", "0:0 /id"}
	if got := places(policy.Problems(err)); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	// The error itself is the first problem, as before.
	var compile *policy.CompileError
	if !errors.As(err, &compile) || compile.Layer != "Bad" || !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Errorf("%v", err)
	}
}

func TestProblemsAreLimited(t *testing.T) {
	t.Parallel()
	var source strings.Builder
	source.WriteString("apiVersion: policy/v1\nid: a\nrules:\n")
	for i := range 2 * policy.MaxProblems {
		source.WriteString("- {id: r" + strconv.Itoa(i) + ", when: nope(), result: {effect: allow}}\n")
	}
	if got := compileProblems(t, source.String()); len(got) != policy.MaxProblems {
		t.Errorf("%d problems", len(got))
	}
	var members strings.Builder
	members.WriteString("apiVersion: policy/v1\nid: a\n")
	for i := range 2 * policy.MaxProblems {
		members.WriteString("m" + strconv.Itoa(i) + ": 1\n")
	}
	if got := compileProblems(t, members.String()); len(got) != policy.MaxProblems {
		t.Errorf("%d problems", len(got))
	}
}

func TestProblemsOfManyLayersAreLimited(t *testing.T) {
	t.Parallel()
	var e policy.Engine
	_, err := e.Compile(t.Context(), policy.Set{Layers: make([]policy.Layer, 5*policy.MaxProblems)}, policy.Dynamic())
	if got := policy.Problems(err); len(got) != policy.MaxProblems {
		t.Errorf("%d problems", len(got))
	}
}

// Past the cost limit every further expression would fail the same way.
func TestProblemsStopAtCost(t *testing.T) {
	t.Parallel()
	e, err := policy.New(policy.WithLimits(policy.Limits{MaxSteps: 1}))
	if err != nil {
		t.Fatal(err)
	}
	rule := policy.Rule{When: "1 == 1", Result: policy.RuleResult{Effect: policy.EffectAllow}}
	one, two := rule, rule
	one.ID, two.ID = "one", "two"
	_, err = e.Compile(t.Context(), oneLayer(policy.Policy{ID: "a", Rules: []policy.Rule{one, two}}), policy.Dynamic())
	if got := policy.Problems(err); len(got) != 1 || got[0].Rule != "one" {
		t.Errorf("%+v", got)
	}
}

func TestProblemsOfOtherErrors(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nil, context.Canceled, policy.ErrIndeterminate, policy.ErrInvalidOption} {
		if got := policy.Problems(err); got != nil {
			t.Errorf("%v: %+v", err, got)
		}
	}
	_, err := policy.SchemaOf[int]()
	if got := policy.Problems(err); len(got) != 1 || got[0].Message != err.Error() {
		t.Errorf("%+v", got)
	}
}

func TestParseFSProblems(t *testing.T) {
	t.Parallel()
	good := "apiVersion: policy/v1\nid: a\n"
	files := fstest.MapFS{
		"a.yaml": {Data: []byte(good)},
		"b.yaml": {Data: []byte("apiVersion: policy/v1\nid: b\nnope: 1\n")},
		"c.json": {Data: []byte("{\"apiVersion\": \"policy/v1\"}")},
		"d.yaml": {Data: []byte(good)},
		"e.txt":  {Data: []byte("")},
	}
	_, err := policy.ParseFS(files, "*")
	var got []string
	for _, p := range policy.Problems(err) {
		got = append(got, p.Document+" "+p.Path+" "+strconv.Itoa(p.Line))
	}
	want := []string{"b.yaml /nope 3", "c.json  1", "d.yaml  0", "e.txt  0"}
	if !slices.Equal(got, want) || !errors.Is(err, policy.ErrInvalidPolicy) || !strings.HasPrefix(err.Error(), "b.yaml: ") {
		t.Errorf("%q %v", got, err)
	}
	policies, sources, err := policy.ParseFSSources(files, "a.yaml")
	if err != nil || len(policies) != 1 || len(sources) != 1 || sources[0].Name() != "a.yaml" {
		t.Errorf("%v %v %v", policies, sources, err)
	}
}

// A number too large for its member passes the shape and fails the decoder.
func TestProblemFromTheDecoder(t *testing.T) {
	t.Parallel()
	_, err := policy.ParseJSON([]byte("{\"apiVersion\": \"policy/v1\", \"id\": \"a\",\n" +
		" \"rules\": [{\"id\": \"r\", \"priority\": 99999999999999999999}]}"))
	got := policy.Problems(err)
	if len(got) != 1 || got[0].Path != "/rules/0/priority" || got[0].Line != 2 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestSchemaProblems(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		parse func([]byte) (*policy.Schema, error)
		data  string
		want  []string
	}{
		{
			"JSON members", policy.ParseSchema,
			"{\"type\": \"object\",\n \"fields\": {\"é\": {\"type\": \"text\", \"extra\": 1}}}",
			[]string{"2:27 /fields/é/type", "2:35 /fields/é/extra"},
		},
		{
			"JSON contradictions", policy.ParseSchema,
			"{\"type\": \"object\", \"fields\": {\n \"a\": {\"type\": \"int\", \"max_items\": 1},\n \"b\": {\"type\": \"int\", \"open\": true}}}",
			[]string{"2:7 /fields/a", "3:7 /fields/b"},
		},
		{
			"YAML contradictions", policy.ParseSchemaYAML,
			"type: list\nitems:\n  type: int\n  items: {type: int}\n",
			[]string{"3:3 /items"},
		},
		{"YAML restriction", policy.ParseSchemaYAML, "type: 010\n", []string{"1:7 /type"}},
		{"not JSON", policy.ParseSchema, "{", []string{"1:2 "}},
	} {
		_, err := tt.parse([]byte(tt.data))
		if got := places(policy.Problems(err)); !errors.Is(err, policy.ErrInvalidSchema) || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q %v", tt.name, got, err)
		}
	}
	s, err := policy.ParseSchemaYAML([]byte("type: object\nfields: {a: {type: int, description: A number}}\n"))
	if err != nil || s.Fields["a"].Description != "A number" {
		t.Errorf("%+v %v", s, err)
	}
}
