package jsonobj_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

type sample struct {
	Name   string            `json:"name,omitempty"`
	Count  int               `json:"count,omitempty"`
	Nested map[string]string `json:"nested,omitempty"`
	Skip   string            `json:"-"`
	hidden string            //nolint:unused // checks that unexported fields are skipped
}

func TestKeys(t *testing.T) {
	t.Parallel()
	got := jsonobj.Keys[sample]()
	want := []string{"name", "count", "nested"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Keys = %v, want %v", got, want)
	}
}

func TestUnmarshalMarshal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		in        string
		wantKnown sample
		wantExtra []string
		wantOut   string
	}{
		{
			name:      "known only",
			in:        `{"name":"a","count":2}`,
			wantKnown: sample{Name: "a", Count: 2},
			wantOut:   `{"count":2,"name":"a"}`,
		},
		{
			name:      "unknown kept",
			in:        `{"name":"a","zeta":[1,2],"alpha":{"x":true}}`,
			wantKnown: sample{Name: "a"},
			wantExtra: []string{"alpha", "zeta"},
			wantOut:   `{"alpha":{"x":true},"name":"a","zeta":[1,2]}`,
		},
		{
			name:      "case sensitive",
			in:        `{"Name":"upper","name":"lower"}`,
			wantKnown: sample{Name: "lower"},
			wantExtra: []string{"Name"},
			wantOut:   `{"Name":"upper","name":"lower"}`,
		},
		{
			name:    "html not escaped",
			in:      `{"name":"a < b && c > d"}`,
			wantOut: `{"name":"a < b && c > d"}`,
			wantKnown: sample{
				Name: "a < b && c > d",
			},
		},
		{
			name:    "empty object",
			in:      ` {} `,
			wantOut: `{}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got sample
			extra, err := jsonobj.Unmarshal([]byte(tt.in), &got)
			if err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if !reflect.DeepEqual(got, tt.wantKnown) {
				t.Errorf("known = %+v, want %+v", got, tt.wantKnown)
			}
			var keys []string
			for _, k := range []string{"Name", "alpha", "zeta"} {
				if _, ok := extra[k]; ok {
					keys = append(keys, k)
				}
			}
			if len(keys) != len(tt.wantExtra) || len(extra) != len(tt.wantExtra) {
				t.Errorf("extra keys = %v, want %v", extra, tt.wantExtra)
			}
			out, err := jsonobj.Marshal(&got, extra)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if string(out) != tt.wantOut {
				t.Errorf("Marshal = %s, want %s", out, tt.wantOut)
			}
		})
	}
}

func TestUnmarshalErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		in        string
		notObject bool
	}{
		{name: "array", in: `[1]`, notObject: true},
		{name: "null", in: `null`, notObject: true},
		{name: "string", in: `"x"`, notObject: true},
		{name: "invalid", in: `{"a":`},
		{name: "empty", in: ``},
		{name: "wrong type", in: `{"count":"x"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var s sample
			_, err := jsonobj.Unmarshal([]byte(tt.in), &s)
			if err == nil {
				t.Fatal("Unmarshal succeeded, want error")
			}
			if got := errors.Is(err, jsonobj.ErrNotObject); got != tt.notObject {
				t.Errorf("errors.Is(ErrNotObject) = %v, want %v (%v)", got, tt.notObject, err)
			}
		})
	}
}

func TestMarshalKnownWins(t *testing.T) {
	t.Parallel()
	out, err := jsonobj.Marshal(&sample{Name: "known"}, map[string]json.RawMessage{"name": json.RawMessage(`"extra"`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"name":"known"}` {
		t.Fatalf("Marshal = %s", out)
	}
	if _, err := jsonobj.Marshal(&sample{}, map[string]json.RawMessage{"bad": json.RawMessage(`{`)}); err == nil {
		t.Fatal("Marshal with invalid extra succeeded")
	}
}

func TestMergeValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, base, overlay, want string
	}{
		{name: "deep", base: `{"a":{"x":1,"y":2},"b":1}`, overlay: `{"a":{"y":3,"z":4}}`, want: `{"a":{"x":1,"y":3,"z":4},"b":1}`},
		{name: "replace scalar", base: `1`, overlay: `2`, want: `2`},
		{name: "object over scalar", base: `1`, overlay: `{"a":1}`, want: `{"a":1}`},
		{name: "array replaced", base: `[1,2]`, overlay: `[3]`, want: `[3]`},
		{name: "empty objects", base: `{}`, overlay: `{}`, want: `{}`},
		{name: "empty overlay", base: `{"a":1}`, overlay: ``, want: `{"a":1}`},
		{name: "null overlay", base: `{"a":1}`, overlay: `null`, want: `null`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := jsonobj.MergeValue(json.RawMessage(tt.base), json.RawMessage(tt.overlay))
			if !jsonobj.Equal(got, []byte(tt.want)) {
				t.Fatalf("MergeValue = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestMergeMapsDoesNotMutate(t *testing.T) {
	t.Parallel()
	base := map[string]json.RawMessage{"a": json.RawMessage(`{"x":1}`)}
	overlay := map[string]json.RawMessage{"a": json.RawMessage(`{"y":2}`), "b": json.RawMessage(`true`)}
	got := jsonobj.MergeMaps(base, overlay)
	if string(base["a"]) != `{"x":1}` || len(base) != 1 {
		t.Fatalf("base mutated: %v", base)
	}
	if !jsonobj.Equal(got["a"], []byte(`{"x":1,"y":2}`)) || string(got["b"]) != "true" {
		t.Fatalf("MergeMaps = %v", got)
	}
	if jsonobj.MergeMaps(nil, nil) != nil {
		t.Fatal("MergeMaps(nil, nil) != nil")
	}
	if jsonobj.Clone(nil) != nil {
		t.Fatal("Clone(nil) != nil")
	}
	c := jsonobj.Clone(base)
	c["a"][0] = 'X'
	if string(base["a"]) != `{"x":1}` {
		t.Fatal("Clone shares bytes")
	}
}

func TestEncode(t *testing.T) {
	t.Parallel()
	out, err := jsonobj.Indent(map[string]any{"b": 1, "a": "<&>"})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"a\": \"<&>\",\n  \"b\": 1\n}\n"
	if string(out) != want {
		t.Fatalf("Indent = %q, want %q", out, want)
	}
	if _, err := jsonobj.Encode(make(chan int)); err == nil {
		t.Fatal("Encode(chan) succeeded")
	}
	if _, err := jsonobj.Indent(make(chan int)); err == nil {
		t.Fatal("Indent(chan) succeeded")
	}
	if jsonobj.Equal([]byte(`{`), []byte(`{"a":1}`)) {
		t.Fatal("Equal of invalid JSON")
	}
}

// FuzzUnmarshal checks that Unmarshal never panics and that whatever it
// accepts reaches a fixpoint after one Marshal.
func FuzzUnmarshal(f *testing.F) {
	f.Add(`{"name":"a","count":1,"x":{"y":[1,"2"]}}`)
	f.Add(`{"Name":"b","nested":{"k":"v"}}`)
	f.Add(`{"name":null}`)
	f.Add(`[]`)
	f.Fuzz(func(t *testing.T, in string) {
		var s sample
		extra, err := jsonobj.Unmarshal([]byte(in), &s)
		if err != nil {
			return
		}
		once, err := jsonobj.Marshal(&s, extra)
		if err != nil {
			t.Fatalf("Marshal after Unmarshal(%q): %v", in, err)
		}
		var s2 sample
		extra2, err := jsonobj.Unmarshal(once, &s2)
		if err != nil {
			t.Fatalf("Unmarshal(%s): %v", once, err)
		}
		twice, err := jsonobj.Marshal(&s2, extra2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(once, twice) {
			t.Fatalf("not a fixpoint:\n%s\n%s", once, twice)
		}
	})
}
