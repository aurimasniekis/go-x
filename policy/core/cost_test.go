package policy_test

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

// allocated is the bytes f allocates. Bounds on it hold work that should grow
// with the input, not with its square, without timing anything.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// The documents that once cost the square of their size: a long key above many
// items, and long keys nested deeply above them.
func longPaths() map[string]string {
	list := "[" + strings.Repeat("0,", 20000) + "0]"
	long := `{"` + strings.Repeat("k", 1<<16) + `":` + list + "}"
	deep := list
	for range 30 {
		deep = `{"` + strings.Repeat("k", 2000) + `":` + deep + "}"
	}
	return map[string]string{"long key": long, "deep keys": deep}
}

// Work may be this many times the size of the document. Copying the keys once
// per item would be thousands of times.
const workPerByte = 400

func TestParsingCostGrowsWithTheDocument(t *testing.T) { //nolint:paralleltest // it measures allocations
	for name, value := range longPaths() {
		accepted := `{"apiVersion":"policy/v1","id":"a","params":` + value + "}"
		refused := `{"apiVersion":"policy/v1","id":"a","zz":1,"params":` + value + "}"
		for call, tt := range map[string]struct {
			document string
			ok       bool
			parse    func([]byte) error
		}{
			"ParseJSON":   {refused, false, func(b []byte) error { _, err := policy.ParseJSON(b); return err }},
			"ParseYAML":   {refused, false, func(b []byte) error { _, err := policy.ParseYAML(b); return err }},
			"JSON source": {accepted, true, func(b []byte) error { _, _, err := policy.ParseJSONSource("a", b); return err }},
			"YAML source": {accepted, true, func(b []byte) error { _, _, err := policy.ParseYAMLSource("a", b); return err }},
		} {
			// YAML takes a key over 1024 characters only after "? ".
			if strings.Contains(call, "YAML") {
				tt.document = strings.ReplaceAll(tt.document, `{"k`, `{? "k`)
			}
			data := []byte(tt.document)
			var err error
			used := allocated(func() { err = tt.parse(data) })
			if (err == nil) != tt.ok {
				t.Errorf("%s, %s: %.200v", call, name, err)
			}
			if used > workPerByte*uint64(len(data)) {
				t.Errorf("%s, %s: %d bytes allocated for %d", call, name, used, len(data))
			}
		}
	}
}

func TestSchemaCostGrowsWithTheDocument(t *testing.T) { //nolint:paralleltest // it measures allocations
	var fields strings.Builder
	fields.WriteString("{")
	for i := range 5000 {
		fields.WriteString(`"f` + strconv.Itoa(i) + `":{},`)
	}
	fields.WriteString(`"z":{}}`)
	under := func(name string, levels int) string {
		s := `{"type":"object","fields":` + fields.String() + "}"
		for range levels {
			s = `{"type":"object","fields":{"` + name + `":` + s + "}}"
		}
		return s
	}
	for name, s := range map[string]string{
		"long key": under(strings.Repeat("k", 1<<16), 1), "deep keys": under(strings.Repeat("k", 2000), 30),
	} {
		for kind, tt := range map[string]struct {
			document string
			ok       bool
		}{
			"accepted":       {s, true},
			"unknown member": {strings.Replace(s, "{", `{"zz":1,`, 1), false},
			"wrong limits":   {strings.ReplaceAll(s, ":{},", `:{"max_items":1},`), false},
		} {
			data := []byte(tt.document)
			var err error
			used := allocated(func() { _, err = policy.ParseSchema(data) })
			if (err == nil) != tt.ok || len(policy.Problems(err)) > policy.MaxProblems {
				t.Errorf("%s, %s: %.200v", name, kind, err)
			}
			if used > workPerByte*uint64(len(data)) {
				t.Errorf("%s, %s: %d bytes allocated for %d", name, kind, used, len(data))
			}
		}
	}
}

func TestVocabularyIsBounded(t *testing.T) { //nolint:paralleltest // it measures allocations
	long := strings.Repeat("k", 1<<16)
	wide := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{}}
	params := map[string]any{}
	for i := range 3000 {
		wide.Fields["f"+strconv.Itoa(i)] = &policy.Schema{}
		params["f"+strconv.Itoa(i)] = 1
	}
	schema := &policy.Schema{Type: policy.TypeObject, Fields: map[string]*policy.Schema{long: wide}}
	var e policy.Engine
	for name, call := range map[string]func() error{
		"attributes": func() error {
			_, err := e.Vocabulary(t.Context(), schema, 0)
			return err
		},
		"parameters": func() error {
			_, err := e.Vocabulary(t.Context(), policy.Dynamic(), 0,
				policy.Policy{ID: "a", Params: map[string]any{long: params}})
			return err
		},
	} {
		var err error
		used := allocated(func() { err = call() })
		// 3000 names of 64 KiB would be 192 MiB.
		if !errors.Is(err, policy.ErrVocabularyTooLarge) || used > 16<<20 {
			t.Errorf("%s: %d bytes allocated, %.200v", name, used, err)
		}
	}
}

func TestVocabularyBoundAndContext(t *testing.T) {
	t.Parallel()
	var e policy.Engine
	for _, tt := range []struct {
		maxBytes int
		want     error
	}{{0, nil}, {1 << 20, nil}, {100, policy.ErrVocabularyTooLarge}, {-1, policy.ErrInvalidOption}} {
		if _, err := e.Vocabulary(t.Context(), policy.Dynamic(), tt.maxBytes); !errors.Is(err, tt.want) {
			t.Errorf("%d: %v", tt.maxBytes, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.Vocabulary(ctx, policy.Dynamic(), 0); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}
