package policy_test

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
)

type text struct{ v string }

func (t text) MarshalText() ([]byte, error) {
	if t.v == "" {
		return nil, errors.New("empty")
	}
	return []byte(t.v), nil
}

type pointerText struct{ v string }

func (t *pointerText) MarshalText() ([]byte, error) { return []byte(t.v), nil }

type Embedded struct {
	Inner string `json:"inner"`
	Name  string `json:"name"`
}

type shapes struct {
	Embedded
	Name    string            `json:"name"`
	ID      text              `json:"id"`
	Ref     *pointerText      `json:"ref"`
	Held    pointerText       `json:"held"`
	When    time.Time         `json:"when"`
	Count   uint8             `json:"count"`
	Ratio   float32           `json:"ratio"`
	Labels  map[string]string `json:"labels"`
	Pair    [2]int            `json:"pair"`
	Empty   []string          `json:"empty"`
	Any     any               `json:"any,omitempty"`
	Flag    bool              `json:"flag,omitempty"`
	Zero    time.Time         `json:"zero,omitzero"`
	Skipped string            `json:"-"`
	NoTag   string
	Max     []string `json:"max" policy:"max=8000"`
	private string
}

func TestInputConversion(t *testing.T) {
	t.Parallel()
	schema, err := policy.SchemaOf[*shapes]()
	if err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("x", 3600)
	in := &shapes{
		Embedded: Embedded{Inner: "i", Name: "hidden"}, Name: "n", ID: text{"id-1"}, Ref: &pointerText{"r"},
		Held: pointerText{"h"}, private: "p", When: time.Date(2030, 1, 1, 1, 0, 0, 0, zone), Count: 3, Ratio: 0.5,
		Labels: map[string]string{"a": "b"}, Pair: [2]int{1, 2}, NoTag: "t", Max: []string{strings.Repeat("a", 8000)},
	}
	when := `inner == "i" and name == "n" and id == "id-1" and ref == "r" and held == "h" and count == 3 and ratio == 0.5 and
		labels.a == "b" and pair[1] == 2 and len(empty) == 0 and NoTag == "t" and when_ok`
	when = strings.Replace(when, "when_ok", `now > when`, 1)
	p := compile(t, newEngine(t), whenRule(when), schema)
	// Passed by pointer so that Held can use its pointer method.
	d, err := p.Evaluate(t.Context(), in, policy.At(time.Date(2030, 1, 1, 0, 0, 1, 0, time.UTC)))
	if err != nil || d.Effect != policy.EffectAllow {
		t.Fatalf("%s %v", d.Effect, err)
	}
	// omitempty and omitzero make a field absent when empty.
	for _, field := range []string{"flag", "zero", "any"} {
		p := compile(t, newEngine(t), whenRule(field+" == nil"), schema)
		if _, err := p.Evaluate(t.Context(), in); !errors.Is(err, policy.ErrMissingAttribute) {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestInputRefused(t *testing.T) {
	t.Parallel()
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"s": {Type: policy.TypeString, Required: true}, "i": {Type: policy.TypeInt}, "f": {Type: policy.TypeFloat},
		"b": {Type: policy.TypeBool}, "t": {Type: policy.TypeTime}, "l": {Type: policy.TypeList},
		"o": {Type: policy.TypeObject}, "a": {},
	}}
	p := compile(t, newEngine(t), whenRule("true"), schema)
	good := map[string]any{"s": "x", "i": 2.0, "f": 2, "b": true, "t": "2030-01-01T00:00:00Z", "a": json.Number("1.5")}
	if _, err := p.Evaluate(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	type bad struct {
		S chan int `json:"s"`
	}
	with := func(k string, v any) map[string]any { return map[string]any{"s": "x", k: v} }
	tests := map[string]any{
		"nil":              nil,
		"not an object":    []any{},
		"missing required": map[string]any{},
		"null required":    map[string]any{"s": nil},
		"undeclared":       with("x", 1),
		"string as int":    with("i", "1"),
		"fraction as int":  with("i", 1.5),
		"huge float":       with("i", 1e300),
		"huge uint":        with("i", uint64(math.MaxUint64)),
		"nan":              with("f", math.NaN()),
		"infinity":         with("a", math.Inf(1)),
		"int as string":    with("s", 1),
		"int as bool":      with("b", 1),
		"bool as int":      with("i", true),
		"bad time":         with("t", "today"),
		"time as string":   with("s", time.Now()),
		"map as list":      with("l", map[string]any{}),
		"list as object":   with("o", []any{}),
		"struct as string": with("s", struct{}{}),
		"nil item":         with("l", []any{nil}),
		"bytes":            with("a", []byte("x")),
		"int keys":         with("a", map[int]int{}),
		"func":             with("a", func() {}),
		"raw json":         with("a", json.RawMessage("1")),
		"bad number":       with("a", json.Number("x")),
		"failing text":     with("s", text{}),
		"not utf-8":        with("s", "\xff"),
		"key not utf-8":    with("a", map[string]any{"\xff": 1}),
		"bad struct":       bad{S: make(chan int)},
	}
	for name, in := range tests {
		if d, err := p.Evaluate(t.Context(), in); !errors.Is(err, policy.ErrInvalidInput) || d.Permit() == nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSchemaOfRefuses(t *testing.T) {
	t.Parallel()
	type loop struct{ Next []*loop }
	type A struct{ X int }
	type B struct{ X int }
	check := func(name string, _ *policy.Schema, err error) {
		t.Helper()
		if !errors.Is(err, policy.ErrInvalidSchema) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s, err := policy.SchemaOf[int]()
	check("not a struct", s, err)
	s, err = policy.SchemaOf[time.Time]()
	check("time", s, err)
	s, err = policy.SchemaOf[loop]()
	check("recursive", s, err)
	s, err = policy.SchemaOf[struct{ B []byte }]()
	check("bytes", s, err)
	s, err = policy.SchemaOf[struct{ M map[int]int }]()
	check("int keys", s, err)
	s, err = policy.SchemaOf[struct{ R json.RawMessage }]()
	check("json marshaler", s, err)
	s, err = policy.SchemaOf[struct{ C chan int }]()
	check("channel", s, err)
	s, err = policy.SchemaOf[struct {
		A
		B
	}]()
	check("ambiguous", s, err)
	s, err = policy.SchemaOf[struct {
		X int `policy:"secret"`
	}]()
	check("unknown tag", s, err)
	s, err = policy.SchemaOf[struct {
		X string `policy:"max=0"`
	}]()
	check("bad max", s, err)
	s, err = policy.SchemaOf[struct {
		X int `json:",string"`
	}]()
	check("string option", s, err)
}

func TestParseSchema(t *testing.T) {
	t.Parallel()
	s, err := policy.ParseSchema([]byte(`{"type":"object","fields":{"a":{"type":"list","items":{"type":"string"},"required":true,"sensitive":true}}}`))
	want := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{
		"a": {Type: policy.TypeList, Items: &policy.Schema{Type: policy.TypeString}, Required: true, Sensitive: true},
	}}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Fatalf("%+v %v", s, err)
	}
	for _, bad := range []string{
		`x`, `{"typ":"object"}`, `{"type":"thing"}`, `{"type":"string","open":true}`, `{"type":"string","items":{}}`,
		`{"type":"object","fields":{"a":null}}`, `{"max_length":-1}`, `{"type":"list","items":{"type":"x"}}`,
		strings.Repeat(`{"type":"list","items":`, 40) + "{}" + strings.Repeat("}", 40),
	} {
		if _, err := policy.ParseSchema([]byte(bad)); !errors.Is(err, policy.ErrInvalidSchema) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
