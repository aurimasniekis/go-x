package redact

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// maxDepth bounds how deep ReplaceAttr descends into nested values. A
// container nested deeper is replaced by [Redacted] rather than shown
// unchecked, which also bounds cycles through pointers, maps and slices.
const maxDepth = 8

func jsonType() reflect.Type  { return reflect.TypeFor[json.Marshaler]() }
func textType() reflect.Type  { return reflect.TypeFor[encoding.TextMarshaler]() }
func errorType() reflect.Type { return reflect.TypeFor[error]() }
func timeType() reflect.Type  { return reflect.TypeFor[time.Time]() }

// walkValue returns v with secrets masked and whether anything changed.
// Maps and structs are walked key-aware: an entry whose key is sensitive
// is replaced by [Redacted] (numbers and booleans stay under keys that only
// look sensitive, as in [Redactor.ReplaceAttr]). Strings and []byte values go
// through [Redactor.Text]; errors through their Error text. Slices, arrays
// and pointers are followed. Walking never calls String, Format, MarshalJSON
// or any other method except Error. Values that are not walked (types that
// marshal themselves, functions, channels, numbers) are left as they are.
//
// When something changed, maps, structs and slices come back as
// map[string]any and []any; otherwise the original value is returned
// so that it keeps its own encoding.
func (r *Redactor) walkValue(c *config, v reflect.Value, depth int) (any, bool) {
	if !v.IsValid() {
		return nil, false
	}
	if v.CanInterface() {
		// Methods of the value itself decide how it encodes: leave it be,
		// except for errors, whose text is masked.
		t := v.Type()
		if t.Implements(errorType()) && (t.Kind() != reflect.Pointer || !v.IsNil()) {
			if e, ok := reflect.TypeAssert[error](v); ok {
				text := e.Error()
				if m := r.Text(text); m != text {
					return m, true
				}
			}
			return nil, false
		}
	}
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		if m := r.Text(s); m != s {
			return m, true
		}
		return nil, false
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return nil, false
		}
		if v.Kind() == reflect.Pointer && selfEncoding(v.Type()) {
			return nil, false
		}
		if depth >= maxDepth {
			return Redacted, true
		}
		return r.walkValue(c, v.Elem(), depth+1)
	case reflect.Map:
		return r.walkMap(c, v, depth)
	case reflect.Struct:
		if selfEncoding(v.Type()) {
			return nil, false
		}
		return r.walkStruct(c, v, depth)
	case reflect.Slice, reflect.Array:
		return r.walkList(c, v, depth)
	default:
		return nil, false
	}
}

// selfEncoding reports whether values of type t choose their own encoding
// (json.Marshaler or encoding.TextMarshaler), which walking must not bypass.
func selfEncoding(t reflect.Type) bool {
	return t.Implements(jsonType()) || t.Implements(textType()) ||
		reflect.PointerTo(t).Implements(jsonType()) || reflect.PointerTo(t).Implements(textType())
}

func (r *Redactor) walkList(c *config, v reflect.Value, depth int) (any, bool) {
	if v.Kind() == reflect.Slice && v.IsNil() {
		return nil, false
	}
	t := v.Type()
	if t.Elem().Kind() == reflect.Uint8 {
		if v.Kind() != reflect.Slice || selfEncoding(t) {
			return nil, false
		}
		s := string(v.Bytes())
		if m := r.Text(s); m != s {
			return m, true
		}
		return nil, false
	}
	switch t.Elem().Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return nil, false // nothing to find, and cheap on big slices
	default:
	}
	if selfEncoding(t) {
		return nil, false
	}
	if depth >= maxDepth {
		return Redacted, true
	}
	out := make([]any, v.Len())
	changed := false
	for i := range out {
		e := v.Index(i)
		if m, ok := r.walkValue(c, e, depth+1); ok {
			out[i], changed = m, true
		} else {
			out[i] = anyOf(e)
		}
	}
	if !changed {
		return nil, false
	}
	return out, true
}

func (r *Redactor) walkMap(c *config, v reflect.Value, depth int) (any, bool) {
	if v.IsNil() || selfEncoding(v.Type()) {
		return nil, false
	}
	if depth >= maxDepth {
		return Redacted, true
	}
	kk := v.Type().Key().Kind()
	if kk != reflect.String && (kk < reflect.Int || kk > reflect.Uint64) {
		return nil, false
	}
	out := make(map[string]any, v.Len())
	changed := false
	it := v.MapRange()
	for it.Next() {
		var key string
		if kk == reflect.String {
			key = it.Key().String()
		} else {
			key = fmt.Sprint(it.Key().Interface())
		}
		val, ch := r.walkEntry(c, key, it.Value(), depth)
		out[key] = val
		changed = changed || ch
	}
	if !changed {
		return nil, false
	}
	return out, true
}

func (r *Redactor) walkStruct(c *config, v reflect.Value, depth int) (any, bool) {
	if depth >= maxDepth {
		return Redacted, true
	}
	out := map[string]any{}
	changed := r.collectFields(c, v, depth, out)
	if !changed {
		return nil, false
	}
	return out, true
}

// collectFields adds the exported fields of v to out under their JSON
// names and reports whether any was masked. Untagged embedded structs are
// flattened, as encoding/json does.
func (r *Redactor) collectFields(c *config, v reflect.Value, depth int, out map[string]any) bool {
	changed := false
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		fv := v.Field(i)
		if f.Anonymous && tag == "" {
			e := fv
			if e.Kind() == reflect.Pointer && !e.IsNil() {
				e = e.Elem()
			}
			if e.Kind() == reflect.Struct && !selfEncoding(e.Type()) {
				if r.collectFields(c, e, depth+1, out) {
					changed = true
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		name := f.Name
		if tag != "" {
			name = tag
		}
		val, ch := r.walkEntry(c, name, fv, depth, f.Name)
		out[name] = val
		changed = changed || ch
	}
	return changed
}

// walkEntry masks one map entry or struct field: by its key first, then by
// walking its value. extra lists further names of the same key (a struct
// field's Go name next to its JSON name).
func (r *Redactor) walkEntry(c *config, key string, v reflect.Value, depth int, extra ...string) (any, bool) {
	m := c.match(key)
	for _, k := range extra {
		m = max(m, c.match(k))
	}
	if m != matchNone {
		e := v
		for e.Kind() == reflect.Interface || e.Kind() == reflect.Pointer {
			if e.IsNil() {
				return anyOf(v), false
			}
			e = e.Elem()
		}
		if m == matchLoose && (plainKind(e.Kind()) || e.Type() == timeType()) {
			return anyOf(v), false
		}
		return Redacted, true
	}
	if m, ok := r.walkValue(c, v, depth+1); ok {
		return m, true
	}
	return anyOf(v), false
}

func plainKind(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// anyOf returns v as an any, or its text when it cannot be read (an
// unexported field reached through embedding).
func anyOf(v reflect.Value) any {
	if v.CanInterface() {
		return v.Interface()
	}
	return strconv.Quote("<unexported>")
}
