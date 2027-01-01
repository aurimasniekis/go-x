package policy_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/policy/core"
)

// A set has effects or typed results, never both, rule by rule too.
func TestRulesCannotMixEffectsAndTypes(t *testing.T) {
	t.Parallel()
	e, err := policy.New(policy.WithResultType("pool", policy.Dynamic()))
	if err != nil {
		t.Fatal(err)
	}
	p := policy.Policy{ID: "a", Strategy: policy.FirstApplicable, Rules: []policy.Rule{
		{ID: "one", Result: policy.RuleResult{Effect: policy.EffectAllow}},
		{ID: "two", Result: policy.RuleResult{Type: "pool"}},
	}}
	_, err = e.Compile(t.Context(), oneLayer(p), policy.Dynamic())
	got := policy.Problems(err)
	if !errors.Is(err, policy.ErrInvalidPolicy) || len(got) != 1 || got[0].Path != "/rules/1/result" ||
		got[0].Message != "effects and typed results cannot be mixed" {
		t.Errorf("%v %+v", err, got)
	}
}

// What is below a sensitive value is sensitive too, and no export holds a
// value of a parameter.
func TestSensitiveIsInherited(t *testing.T) {
	t.Parallel()
	leaf := func() *policy.Schema { return &policy.Schema{Type: policy.TypeString} }
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"list": {Type: policy.TypeList, Sensitive: true, Items: leaf()},
		"object": {
			Type: policy.TypeObject, Sensitive: true, Open: true, Items: leaf(),
			Fields: map[string]*policy.Schema{"member": leaf()},
		},
	}}
	b, err := schema.JSONSchema()
	if err != nil {
		t.Fatal(err)
	}
	// The list, its items, the object, its member and its other members.
	if n := strings.Count(string(b), `"x-sensitive":true`); n != 5 {
		t.Errorf("%d marks in %s", n, b)
	}
	var e policy.Engine
	v, err := e.Vocabulary(t.Context(), schema, 0, policy.Policy{ID: "a", Params: map[string]any{
		"text": "hidden-value", "list": []any{"hidden-item"}, "object": map[string]any{"n": 918273},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range v.Attributes {
		if a.Name != "now" && !a.Sensitive {
			t.Errorf("%s is not marked", a.Name)
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"hidden-value", "hidden-item", "918273"} {
		if strings.Contains(string(out), value) {
			t.Errorf("%s is in %s", value, out)
		}
	}
}

// Texts of problems come from the document: they are escaped and cut.
func TestProblemTextsAreClean(t *testing.T) {
	t.Parallel()
	override := string(rune(0x202e))
	long := strings.Repeat("x", 5000)
	var e policy.Engine
	_, compiled := e.Compile(t.Context(), oneLayer(policy.Policy{ID: override + long, Rules: []policy.Rule{
		{ID: override + long, When: "true", Result: policy.RuleResult{Effect: policy.EffectAllow}},
	}}), policy.Dynamic())
	_, parsed := policy.ParseJSON([]byte(`{"apiVersion":"policy/v1","id":"a","` + override + long + `":1}`))
	for name, err := range map[string]error{"compile": compiled, "parse": parsed} {
		got := policy.Problems(err)
		if len(got) == 0 {
			t.Fatalf("%s: %v", name, err)
		}
		for _, p := range got {
			for _, text := range []string{p.Policy, p.Rule, p.Path, p.Message} {
				if strings.Contains(text, override) || len(text) > 1100 {
					t.Errorf("%s: %d bytes: %.80q", name, len(text), text)
				}
			}
		}
	}
}

// Of equal policies the nth of the set is in the nth equal source.
func TestEqualPoliciesAndTheirSources(t *testing.T) {
	t.Parallel()
	const one = "apiVersion: policy/v1\nid: same\nrules:\n- id: r\n  when: nope()\n  result: {effect: allow}\n"
	const two = "# another form\n\n{apiVersion: policy/v1, id: same, rules: [{id: r, result: {effect: allow}, when: nope()}]}\n"
	a, first, err := policy.ParseYAMLSource("a.yaml", []byte(one))
	if err != nil {
		t.Fatal(err)
	}
	b, second, err := policy.ParseYAMLSource("b.yaml", []byte(two))
	if err != nil {
		t.Fatal(err)
	}
	var e policy.Engine
	_, err = e.Compile(t.Context(), policy.Set{Layers: []policy.Layer{
		{Name: "one", Mode: policy.Grant, Policies: []policy.Policy{a}},
		{Name: "two", Mode: policy.Guard, Policies: []policy.Policy{b}},
	}}, policy.Dynamic())
	documents := func(sources ...*policy.Source) []string {
		var out []string
		for _, p := range policy.Problems(err, sources...) {
			out = append(out, p.Layer+" "+p.Document+" "+strconv.Itoa(p.Line)+":"+strconv.Itoa(p.Column))
		}
		return out
	}
	// The duplicate id is the second; each expression is in its own file.
	want := []string{"one a.yaml 5:9", "two b.yaml 3:29", "two b.yaml 3:82"}
	if got := documents(first, second); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	// With one source for two equal policies, which one it is cannot be told.
	for _, p := range policy.Problems(err, first) {
		if p.Document != "" {
			t.Errorf("%+v", p)
		}
	}
	for _, p := range policy.Problems(err, first, second, first) {
		if p.Document != "" {
			t.Errorf("%+v", p)
		}
	}
}

// endsAfter is a context that is done from its nth look at Err on.
type endsAfter struct {
	context.Context //nolint:containedctx // it is the context
	looks           *int
}

func (c endsAfter) Err() error {
	if *c.looks--; *c.looks < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// A context that ends during Compile is not a problem of the policies.
func TestAnEndedContextIsNoProblem(t *testing.T) {
	t.Parallel()
	p := policy.Policy{ID: "a"}
	for i := range 40 {
		when := "true"
		if i == 0 {
			when = "nope()"
		}
		p.Rules = append(p.Rules, policy.Rule{
			ID: "r" + strconv.Itoa(i), When: when, Result: policy.RuleResult{Effect: policy.EffectAllow},
		})
	}
	var e policy.Engine
	for looks, want := range map[int]int{4: 1, 1: 0} {
		_, err := e.Compile(endsAfter{t.Context(), &looks}, oneLayer(p), policy.Dynamic())
		got := policy.Problems(err)
		if len(got) != want || want == 0 && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%v: %d problems: %+v", err, len(got), got)
		}
	}
}

func TestProblemsOfManyFilesAreLimited(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{}
	for i := range 3 * policy.MaxProblems {
		files["p"+strconv.Itoa(i)+".yaml"] = &fstest.MapFile{Data: []byte("apiVersion: policy/v1\nid: a\nx: 1\ny: 1\n")}
	}
	_, err := policy.ParseFS(files, "*.yaml")
	if got := policy.Problems(err); len(got) != policy.MaxProblems {
		t.Errorf("%d problems", len(got))
	}
}

func TestNumbersOutOfRangeAreListed(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`{"apiVersion":"policy/v1","id":"a","params":{"n":1e400},"x":1}`,
		`{"apiVersion":"policy/v1","id":"a","params":{"n":1e400},"rules":[{"id":"r","priority":99999999999999999999}]}`,
	} {
		_, err := policy.ParseJSON([]byte(source))
		got := policy.Problems(err)
		if len(got) != 2 || !slices.ContainsFunc(got, func(p policy.Problem) bool {
			return p.Path == "/params/n" && p.Message == "this number is out of range" && p.Column == 50
		}) {
			t.Errorf("%s: %+v", source, got)
		}
	}
}

// The document schema accepts an empty strategy, as Compile does.
func TestEmptyStrategy(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"apiVersion":"policy/v1","id":"a","strategy":""}`)
	p, err := policy.ParseJSON(doc)
	if err != nil {
		t.Fatal(err)
	}
	var e policy.Engine
	if _, err := e.Compile(t.Context(), oneLayer(p), policy.Dynamic()); err != nil {
		t.Fatal(err)
	}
	if problems := validate(policy.DocumentSchema(), doc); len(problems) > 0 {
		t.Errorf("%q", problems)
	}
	_, err = policy.ParseJSON([]byte(`{"apiVersion":"policy/v1","id":"a","strategy":"","x":1}`))
	if got := policy.Problems(err); len(got) != 1 {
		t.Errorf("%+v", got)
	}
}
