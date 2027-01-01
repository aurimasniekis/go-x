package policy_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

func FuzzParseJSON(f *testing.F) {
	f.Add([]byte(repositoryJSON))
	f.Add([]byte(`{"apiVersion":"policy/v1","id":"a","params":{"x":1e309}}`))
	f.Fuzz(func(t *testing.T, data []byte) { checkParsed(t, data, policy.ParseJSON) })
}

func FuzzParseYAML(f *testing.F) {
	f.Add([]byte(repositoryYAML))
	f.Add([]byte("apiVersion: policy/v1\nid: a\nparams: {x: &y 1, z: *y}\n"))
	f.Fuzz(func(t *testing.T, data []byte) { checkParsed(t, data, policy.ParseYAML) })
}

// A parsed policy has one canonical form, which parses back to the same digest.
func checkParsed(t *testing.T, data []byte, parse func([]byte) (policy.Policy, error)) {
	t.Helper()
	p, err := parse(data)
	if err != nil {
		if !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Fatalf("error %v", err)
		}
		return
	}
	canonical, err := p.Canonical()
	if err != nil || len(canonical) > 1<<20 {
		return
	}
	again, err := policy.ParseJSON(canonical)
	if err != nil {
		t.Fatalf("canonical form does not parse: %v\n%s", err, canonical)
	}
	first, err1 := p.Digest()
	second, err2 := again.Digest()
	if err1 != nil || err2 != nil || first != second {
		t.Fatalf("digest changed: %s %s %v %v", first, second, err1, err2)
	}
}

// Whatever compiles must evaluate without a panic, and an error never permits.
func FuzzCompile(f *testing.F) {
	for _, seed := range []string{
		`name == "a" and subject.team != "b"`, `any(tags, # matches "x")`, `(subject?.a?.b ?? 0) > 1`,
		`now - created > duration("1h")`, `tags[number] == name`, `subject[name] in tags`, `string(subject) == ""`,
		`len(upper(name) + name) > number % 0`, `date(name) < created`, `(optional ?? name)?.x == nil`,
	} {
		f.Add(seed)
	}
	e := newEngine(f, policy.WithStandardFunctions())
	schema := inputSchema(f)
	f.Fuzz(func(t *testing.T, source string) {
		p, err := e.Compile(t.Context(), whenRule(source), schema)
		if err != nil {
			if !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Fatalf("%q: %v", source, err)
			}
			return
		}
		for _, in := range []input{{}, {Name: "a", Tags: []string{"a"}, Subject: map[string]any{"a": []any{1}}}} {
			d, err := p.Evaluate(t.Context(), in)
			if err != nil && (!errors.Is(err, policy.ErrIndeterminate) || d.Permit() == nil) {
				t.Fatalf("%q: %+v, %v", source, d, err)
			}
		}
	})
}
