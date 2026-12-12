// Package jsonobj encodes Go structs as JSON objects that keep unknown keys,
// and merges JSON objects.
//
// A struct that round-trips unknown keys declares its known fields with
// json tags and an Extra map[string]json.RawMessage tagged `json:"-"`.
// [Marshal] writes the known fields and Extra as one object with sorted
// keys; [Unmarshal] fills the known fields from exactly matching keys and
// returns every other key. Unlike encoding/json, known keys match case
// sensitively, so "Model" is an unknown key next to "model".
//
// Output never escapes '<', '>' and '&', so shell commands stay readable.
package jsonobj

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// ErrNotObject reports JSON that is not an object where one is required.
var ErrNotObject = errors.New("jsonobj: not a JSON object")

// Encode returns the JSON encoding of v without HTML escaping and without
// a trailing newline. Map keys are sorted, as with json.Marshal.
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("jsonobj: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Indent returns v encoded like [Encode], indented by two spaces and
// ending in a newline: the form written to files.
func Indent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("jsonobj: %w", err)
	}
	return buf.Bytes(), nil
}

// Keys returns the JSON names of the exported, tagged fields of the struct
// type T, in declaration order. Fields tagged "-" or without a tag are
// skipped.
func Keys[T any]() []string {
	t := reflect.TypeFor[T]()
	keys := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		tag, ok := f.Tag.Lookup("json")
		if !ok || !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}

// Marshal encodes known (a pointer to a struct without MarshalJSON) and
// extra as one JSON object with sorted keys. A key present in both is
// taken from known.
func Marshal[T any](known *T, extra map[string]json.RawMessage) ([]byte, error) {
	b, err := Encode(known)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, fmt.Errorf("jsonobj: %w", err)
	}
	for k, v := range extra {
		if _, set := obj[k]; !set {
			obj[k] = v
		}
	}
	return Encode(obj)
}

// Unmarshal decodes the JSON object data: keys that exactly match a json
// tag of T fill known, and every other key is returned. It returns an
// error wrapping [ErrNotObject] if data is not an object (null included),
// or the decoding error of a known field.
func Unmarshal[T any](data []byte, known *T) (map[string]json.RawMessage, error) {
	obj, err := Object(data)
	if err != nil {
		return nil, err
	}
	names := Keys[T]()
	knownObj := make(map[string]json.RawMessage, len(names))
	var extra map[string]json.RawMessage
	for k, v := range obj {
		if slices.Contains(names, k) {
			knownObj[k] = v
			continue
		}
		if extra == nil {
			extra = map[string]json.RawMessage{}
		}
		extra[k] = v
	}
	b, err := json.Marshal(knownObj)
	if err != nil {
		return nil, fmt.Errorf("jsonobj: %w", err)
	}
	if err := json.Unmarshal(b, known); err != nil {
		return nil, fmt.Errorf("jsonobj: %w", err)
	}
	return extra, nil
}

// Object decodes data as a JSON object. It returns an error wrapping
// [ErrNotObject] for any other JSON value, null included, and the
// decoding error for invalid JSON.
func Object(data []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("jsonobj: invalid JSON: %w", json.Unmarshal(trimmed, new(any)))
		}
		return nil, ErrNotObject
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("jsonobj: %w", err)
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	return obj, nil
}

// MergeValue merges overlay into base: when both are JSON objects, keys
// are merged recursively and overlay wins; otherwise the result is
// overlay. An empty overlay leaves base. Neither input is modified.
func MergeValue(base, overlay json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(overlay)) == 0 {
		return slices.Clone(base)
	}
	bo, berr := Object(base)
	oo, oerr := Object(overlay)
	if berr != nil || oerr != nil {
		return slices.Clone(overlay)
	}
	m := MergeMaps(bo, oo)
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	merged, err := Encode(m)
	if err != nil {
		return slices.Clone(overlay)
	}
	return merged
}

// MergeMaps merges overlay into a copy of base with [MergeValue] per key.
// It returns nil when both are empty.
func MergeMaps(base, overlay map[string]json.RawMessage) map[string]json.RawMessage {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(base)+len(overlay))
	for k, v := range base {
		out[k] = slices.Clone(v)
	}
	for k, v := range overlay {
		if b, ok := out[k]; ok {
			out[k] = MergeValue(b, v)
			continue
		}
		out[k] = slices.Clone(v)
	}
	return out
}

// Clone returns a deep copy of m, or nil when m is empty.
func Clone(m map[string]json.RawMessage) map[string]json.RawMessage {
	if len(m) == 0 {
		return nil
	}
	out := maps.Clone(m)
	for k, v := range out {
		out[k] = slices.Clone(v)
	}
	return out
}

// Equal reports whether a and b hold the same JSON value, ignoring
// formatting and key order. Invalid JSON is equal only byte for byte.
func Equal(a, b []byte) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(va, vb)
}
