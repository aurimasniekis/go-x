package document_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

func TestUnmarshalKeepsNumbers(t *testing.T) {
	t.Parallel()
	var got map[string]any
	if err := document.Unmarshal([]byte(`{"big":9007199254740993,"list":[1.5],"text":"1"}`), &got); err != nil {
		t.Fatal(err)
	}
	if got["big"] != json.Number("9007199254740993") || got["text"] != "1" {
		t.Errorf("got %#v", got)
	}
	if list, ok := got["list"].([]any); !ok || list[0] != json.Number("1.5") {
		t.Errorf("list = %#v", got["list"])
	}
}

func TestUnmarshalRefuses(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"unknown member": `{"b":1}`,
		"duplicate key":  `{"a":1,"a":2}`,
		"second value":   `{} {}`,
		// Valid but for its size.
		"too large": `{"a":"` + strings.Repeat("a", document.MaxBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var v struct {
				A any `json:"a"`
			}
			if err := document.Unmarshal([]byte(data), &v); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestToJSON(t *testing.T) {
	t.Parallel()
	got, err := document.ToJSON([]byte("b: [1, 1.5, true, x]\na: {c: d}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a":{"c":"d"},"b":[1,1.5,true,"x"]}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestToJSONRefuses(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"empty":         "",
		"syntax":        "a: [",
		"two documents": "a: 1\n---\nb: 2\n",
		"anchor":        "a: &x 1\n",
		"alias":         "a: &x 1\nb: *x\n",
		"merge":         "a: {<<: {b: 1}}\n",
		"tag":           "a: !!str 1\n",
		"key":           "1: a\n",
		"duplicate":     "a: 1\na: 2\n",
		"date":          "a: 2027-01-01\n",
		"octal":         "a: 010\n",
		"infinity":      "a: .inf\n",
		"bool":          "a: !!bool yes\n",
		"deep":          "a: " + strings.Repeat("[", 80) + strings.Repeat("]", 80),
		"deep in list":  "- " + strings.Repeat("[", 80) + strings.Repeat("]", 80),
		// Valid but for its size.
		"too large": "a: 1\n#" + strings.Repeat("a", document.MaxBytes),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if b, err := document.ToJSON([]byte(data)); err == nil {
				t.Errorf("accepted as %s", b)
			}
		})
	}
}
