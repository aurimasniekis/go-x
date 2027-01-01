package policy_test

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/internal/document"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

var fence = regexp.MustCompile("(?s)```(?:yaml|json)\n(.*?\n)```")

// examples returns every whole document of that version in the README, the
// guides and the test data, as JSON.
func examples(t *testing.T, version string) map[string][]byte {
	t.Helper()
	var files []string
	for _, pattern := range []string{"*.md", "docs/*.md", "cmd/policy/testdata/*.yaml"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	out := map[string][]byte{}
	for _, name := range files {
		data, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatal(err)
		}
		blocks := []string{string(data)}
		if filepath.Ext(name) == ".md" {
			blocks = nil
			for _, m := range fence.FindAllStringSubmatch(string(data), -1) {
				blocks = append(blocks, m[1])
			}
		}
		for i, block := range blocks {
			if !strings.Contains(block, "apiVersion: "+version+"\n") {
				continue
			}
			b, err := document.ToJSON([]byte(block))
			if err != nil {
				t.Fatalf("%s, block %d: %v", name, i, err)
			}
			out[name+" "+string(rune('a'+i))] = b
		}
	}
	return out
}

func TestDocumentSchemas(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		version string
		schema  []byte
		parse   func([]byte) error
		refused []string
	}{
		{
			policy.APIVersion, policy.DocumentSchema(),
			func(b []byte) error { _, err := policy.ParseJSON(b); return err },
			[]string{
				`{"id":"a"}`,
				`{"apiVersion":"policy/v1","id":"a","extra":1}`,
				`{"apiVersion":"policy/v1","id":7}`,
				`{"apiVersion":"policy/v1","id":"A"}`,
				`{"apiVersion":"policy/v1","id":"a","rules":{}}`,
				`{"apiVersion":"policy/v1","id":"a","rules":[{"id":"r","extra":1}]}`,
				`{"apiVersion":"policy/v1","id":"a","rules":[{"id":"r","when":true}]}`,
				`{"apiVersion":"policy/v1","id":"a","rules":[{"id":"r","when":""}]}`,
				`{"apiVersion":"policy/v1","id":"a","default":{"effect":"maybe"}}`,
				`{"apiVersion":"policy/v1","id":"a","params":{"x":null}}`,
				`{"apiVersion":"policy/v1","id":"a","name":null}`,
			},
		},
		{
			policytest.APIVersion, policytest.DocumentSchema(),
			func(b []byte) error { _, err := policytest.ParseJSON(b); return err },
			[]string{
				`{"cases":[{"name":"a"}]}`,
				`{"apiVersion":"policy/test/v1","cases":[]}`,
				`{"apiVersion":"policy/test/v1","cases":[{"name":"a","extra":1}]}`,
				`{"apiVersion":"policy/test/v1","cases":[{"name":7}]}`,
				`{"apiVersion":"policy/test/v1","cases":[{"name":"a","expect":{"effect":"yes"}}]}`,
				`{"apiVersion":"policy/test/v1","cases":[{"name":"a","expect":{"reasons":"x"}}]}`,
			},
		},
	} {
		found := examples(t, tt.version)
		if len(found) == 0 {
			t.Fatalf("no %s examples", tt.version)
		}
		for name, doc := range found {
			if problems := validate(tt.schema, doc); len(problems) > 0 {
				t.Errorf("%s: %q", name, problems)
			}
		}
		for _, doc := range tt.refused {
			if len(validate(tt.schema, []byte(doc))) == 0 {
				t.Errorf("the schema of %s accepts %s", tt.version, doc)
			}
		}
	}
}

// Every member of a document is in its schema, with a description: a field
// added to the Go types cannot be left out.
func TestDocumentSchemasAreComplete(t *testing.T) {
	t.Parallel()
	var walk func(at string, s map[string]any)
	walk = func(at string, s map[string]any) {
		properties, _ := s["properties"].(map[string]any)
		for name, p := range properties {
			child, _ := p.(map[string]any)
			if child["description"] == nil {
				t.Errorf("%s.%s has no description", at, name)
			}
			walk(at+"."+name, child)
		}
		if items, ok := s["items"].(map[string]any); ok {
			walk(at+"[]", items)
		}
	}
	for _, schema := range [][]byte{policy.DocumentSchema(), policytest.DocumentSchema()} {
		var s map[string]any
		if err := json.Unmarshal(schema, &s); err != nil {
			t.Fatal(err)
		}
		walk("document", s)
	}
}

type exported struct {
	Subject struct {
		Team  string   `json:"team" policy:"max=8" policydoc:"The team"`
		Token string   `json:"token,omitempty" policy:"sensitive"`
		Roles []string `json:"roles" policy:"items=2"`
	} `json:"subject" policydoc:"Who asks"`
	Labels map[string]int `json:"labels,omitempty" policy:"sensitive"`
	Extra  any            `json:"extra,omitempty"`
	At     float64        `json:"at,omitempty"`
	Since  *bool          `json:"since"`
}

func TestSchemaJSONSchema(t *testing.T) {
	t.Parallel()
	s, err := policy.SchemaOf[exported]()
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.JSONSchema()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false,` +
		`"properties":{"at":{"type":"number"},"extra":{},` +
		`"labels":{"additionalProperties":{"type":"integer","x-sensitive":true},"type":"object","x-sensitive":true},` +
		`"since":{"type":"boolean"},` +
		`"subject":{"additionalProperties":false,"description":"Who asks","properties":{` +
		`"roles":{"items":{"type":"string"},"maxItems":2,"type":"array"},` +
		`"team":{"description":"The team","maxLength":8,"type":"string"},` +
		`"token":{"type":"string","x-sensitive":true}},"required":["roles","team"],"type":"object"}},` +
		`"required":["subject"],"type":"object"}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for doc, ok := range map[string]bool{
		`{"subject":{"team":"a","roles":[]}}`:                       true,
		`{"subject":{"team":"a","roles":[]},"labels":{"x":1}}`:      true,
		`{"subject":{"team":"a","roles":[]},"nope":1}`:              false,
		`{"subject":{"team":1,"roles":[]}}`:                         false,
		`{"subject":{"team":"a","roles":["a","b","c"]}}`:            false,
		`{"subject":{"team":"a"}}`:                                  false,
		`{"subject":{"team":"a","roles":[]},"labels":{"x":"y"}}`:    false,
		`{"subject":{"team":"123456789","roles":[]},"extra":[1,2]}`: false,
	} {
		if problems := validate(got, []byte(doc)); (len(problems) == 0) != ok {
			t.Errorf("%s: %q", doc, problems)
		}
	}
	timed, err := (&policy.Schema{Type: policy.TypeObject, Open: true, Fields: map[string]*policy.Schema{
		"when": {Type: policy.TypeTime},
	}}).JSONSchema()
	if err != nil || !strings.Contains(string(timed), `"format":"date-time"`) || strings.Contains(string(timed), "additionalProperties") {
		t.Errorf("%s %v", timed, err)
	}
	if _, err := (&policy.Schema{Type: "no"}).JSONSchema(); !errors.Is(err, policy.ErrInvalidSchema) {
		t.Errorf("%v", err)
	}
}

func TestVocabulary(t *testing.T) {
	t.Parallel()
	e, err := policy.New(
		policy.WithStandardFunctions(policy.FuncGlob),
		policy.WithFunction("owns", func(string, []string, map[string]int) bool { return true }, "who owns it"),
		policy.WithObligationType("log", nil, policy.Repeat),
		policy.WithObligationType("use", &policy.Schema{Type: policy.TypeObject}, policy.Single),
		policy.WithResultType("pool", nil),
	)
	if err != nil {
		t.Fatal(err)
	}
	schema := &policy.Schema{Type: policy.TypeObject, Open: true, Fields: map[string]*policy.Schema{
		"subject": {Type: policy.TypeObject, Required: true, Sensitive: true, Fields: map[string]*policy.Schema{
			"a b":    {Type: policy.TypeString},
			"groups": {Type: policy.TypeList, Items: &policy.Schema{Type: policy.TypeString}},
			"tags":   {Type: policy.TypeObject, Open: true, Items: &policy.Schema{Type: policy.TypeInt}},
		}},
	}}
	v, err := e.Vocabulary(t.Context(), schema, 0,
		policy.Policy{ID: "none"},
		policy.Policy{ID: "a", Params: map[string]any{
			"s": "x", "i": 1, "f": 1.5, "b": true, "l": []string{"a"}, "o": map[string]any{"in": 2},
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range v.Attributes {
		names = append(names, a.Name+":"+string(a.Type))
		if strings.HasPrefix(a.Name, "subject") && !a.Sensitive {
			t.Errorf("%s is not marked sensitive", a.Name)
		}
	}
	want := []string{
		"now:time", "subject:object", `subject["a b"]:string`, "subject.groups:list", "subject.groups[]:string",
		"subject.tags:object", "subject.tags.*:int",
	}
	if !slices.Equal(names, want) || !v.Open {
		t.Errorf("%q", names)
	}
	names = nil
	for _, a := range v.Parameters[0].Attributes {
		names = append(names, a.Name+":"+string(a.Type))
	}
	want = []string{
		"params.b:bool", "params.f:float", "params.i:int", "params.l:list", "params.o:object", "params.o.in:int", "params.s:string",
	}
	if len(v.Parameters) != 1 || v.Parameters[0].Policy != "a" || !slices.Equal(names, want) {
		t.Errorf("%q", names)
	}
	var signatures []string
	for _, f := range v.Functions {
		if !f.Builtin {
			signatures = append(signatures, f.Signature)
		}
		if f.Description == "" || f.Signature == "" {
			t.Errorf("%+v", f)
		}
	}
	want = []string{"glob(string, string) bool", "owns(string, list of string, map of int) bool"}
	if !slices.Equal(signatures, want) {
		t.Errorf("%q", signatures)
	}
	if len(v.Obligations) != 2 || v.Obligations[0].Merge != "repeat" || v.Obligations[1].Merge != "single" ||
		len(v.Results) != 1 || v.Results[0].Merge != "" {
		t.Errorf("%+v %+v", v.Obligations, v.Results)
	}
}

func TestVocabularyRefuses(t *testing.T) {
	t.Parallel()
	var e policy.Engine
	for _, s := range []*policy.Schema{nil, {Type: policy.TypeString}, {Type: policy.TypeObject, Fields: map[string]*policy.Schema{"now": {}}}} {
		if _, err := e.Vocabulary(t.Context(), s, 0); !errors.Is(err, policy.ErrInvalidSchema) {
			t.Errorf("%v", err)
		}
	}
	var deep any = 1
	for range 40 {
		deep = map[string]any{"a": deep}
	}
	for _, params := range []map[string]any{{"x": deep}, {"x": func() {}}} {
		_, err := e.Vocabulary(t.Context(), policy.Dynamic(), 0, policy.Policy{ID: "a", Params: params})
		if !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("%v", err)
		}
	}
}

// The listed built-ins are exactly those expressions may call.
func TestVocabularyListsEveryBuiltin(t *testing.T) {
	t.Parallel()
	var e policy.Engine
	v, err := e.Vocabulary(t.Context(), policy.Dynamic(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range v.Functions {
		name, _, _ := strings.Cut(f.Signature, "(")
		if name != f.Name {
			t.Errorf("%s: %s", f.Name, f.Signature)
		}
	}
	if len(v.Functions) != 19 {
		t.Errorf("%d built-ins", len(v.Functions))
	}
}
