package document_test

import (
	"encoding/json/v2"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

type doc struct {
	Name   string            `json:"name"`
	Kind   string            `json:"kind,omitempty"`
	Count  int               `json:"count,omitzero"`
	Ratio  float64           `json:"ratio,omitzero"`
	On     bool              `json:"on,omitzero"`
	At     time.Time         `json:"at,omitzero"`
	Labels map[string]string `json:"labels,omitempty"`
	Items  []*doc            `json:"items,omitempty"`
	Any    any               `json:"any,omitempty"`
	Plain  string
	Skip   string `json:"-"`
}

func docShape() *document.Shape {
	return document.ShapeOf(reflect.TypeFor[*doc](), func(_ reflect.Type, s *document.Shape) {
		s.Required = []string{"name"}
		s.Fields["name"].NonEmpty = true
		s.Fields["kind"].Enum = []string{"a", "b"}
	})
}

func TestCheck(t *testing.T) {
	t.Parallel()
	tree, _ := document.YAMLTree([]byte("name: ''\nkind: c\ncount: 1.5\nratio: x\non: 1\nat: never\n" +
		"labels: {a: 1}\nitems: [{}, {name: x, nope: 1}]\nany: null\nPlain: [1]\nSkip: x\n"))
	var got []string
	for _, p := range tree.Check(docShape(), false) {
		got = append(got, strconv.Itoa(p.Line)+" "+p.Path+": "+p.Message)
	}
	want := []string{
		"1 /name: this must not be empty",
		"2 /kind: this must be one of a, b",
		"3 /count: this must be an integer",
		"4 /ratio: this is a string, not a number",
		"5 /on: this is a number, not a boolean",
		"6 /at: this is not an RFC 3339 time",
		"7 /labels/a: this is a number, not a string",
		"8 /items/0: \"name\" is required",
		"8 /items/1/nope: unknown member \"nope\"",
		"9 /any: null is not a value; leave the key out",
		"10 /Plain: this is a list, not a string",
		"11 /Skip: unknown member \"Skip\"",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if tree.Check(docShape(), true)[9].Path != "/Plain" {
		t.Error("null is reported where it is accepted")
	}
}

func TestLocate(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	data := []byte(`{"name": "a", "count": 99999999999999999999}`)
	var d doc
	decodeErr := json.Unmarshal(data, &d)
	tree, _ := document.JSONTree(data)
	for _, tt := range []struct {
		err    error
		path   string
		column int
	}{
		{cause, "", 0},
		{decodeErr, "/count", 24},
		{&document.Error{Err: cause, Problems: []document.Problem{{Path: "/name"}}}, "/name", 10},
	} {
		err := document.Locate(tt.err, tree, nil, docShape(), false)
		e, ok := errors.AsType[*document.Error](err)
		if !ok || len(e.Problems) != 1 || e.Problems[0].Path != tt.path || e.Problems[0].Column != tt.column {
			t.Errorf("%v: %+v", tt.err, err)
		}
	}
	// What the reader refused is not reported as the wrong type too.
	bad, found := document.YAMLTree([]byte("name: 010\n"))
	e, ok := errors.AsType[*document.Error](document.Locate(cause, bad, found, docShape(), false))
	if !ok || len(e.Problems) != 1 || e.Error() != "cause" || !errors.Is(e, cause) {
		t.Errorf("%+v", e)
	}
}

func TestShapeJSONSchema(t *testing.T) {
	t.Parallel()
	s := document.ShapeOf(reflect.TypeFor[struct {
		A []int          `json:"a"`
		B map[string]any `json:"b"`
		C time.Time      `json:"c"`
	}](), func(_ reflect.Type, s *document.Shape) {
		s.Fields["a"].NonEmpty = true
		s.Required = []string{"a"}
	})
	got, err := json.Marshal(s.JSONSchema(false), json.Deterministic(true))
	const want = `{"additionalProperties":false,"properties":{"a":{"items":{"type":"integer"},"minItems":1,"type":"array"},` +
		`"b":{"additionalProperties":{"not":{"type":"null"}},"type":"object"},"c":{"format":"date-time","type":"string"}},` +
		`"required":["a"],"type":"object"}`
	if err != nil || string(got) != want {
		t.Errorf("%s %v", got, err)
	}
}
