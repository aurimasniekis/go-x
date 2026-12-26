package settings

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// field is one top-level JSON field of a section's type.
type field struct {
	name string
	// omittable is set for omitempty and omitzero fields, which the encoder
	// may leave out.
	omittable bool
}

// customCodec reports whether t or *t encodes or decodes itself, which would
// hide its fields.
func customCodec(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(reflect.TypeFor[json.Marshaler]()) ||
		p.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
		p.Implements(reflect.TypeFor[encoding.TextMarshaler]()) ||
		p.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

// typeFields returns the top-level JSON fields of the struct type t,
// promoting those of embedded structs as encoding/json does.
func typeFields(t reflect.Type) ([]field, error) {
	var out []field
	for sf := range t.Fields() {
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, rest, _ := strings.Cut(tag, ",")
		opts := strings.Split(rest, ",")
		for _, o := range []string{"embed", "inline", "unknown"} {
			if slices.Contains(opts, o) {
				return nil, fmt.Errorf("%w: field %s: the %q JSON option is not supported", ErrInvalidOption, sf.Name, o)
			}
		}
		if sf.Anonymous && name == "" {
			if sf.Type.Kind() == reflect.Pointer && sf.Type.Elem().Kind() == reflect.Struct {
				return nil, fmt.Errorf("%w: field %s: embedded struct pointers are not supported", ErrInvalidOption, sf.Name)
			}
			if sf.Type.Kind() == reflect.Struct {
				inner, err := typeFields(sf.Type)
				if err != nil {
					return nil, err
				}
				out = append(out, inner...)
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		out = append(out, field{name: name, omittable: slices.Contains(opts, "omitempty") || slices.Contains(opts, "omitzero")})
	}
	return out, nil
}

// secretField returns the name of a JSON field, at any depth of t, that
// matches one of secrets the way encoding/json matches names (ignoring case).
func secretField(t reflect.Type, secrets []string, seen map[reflect.Type]bool) string {
	if seen[t] {
		return ""
	}
	seen[t] = true
	switch t.Kind() { //nolint:exhaustive // other kinds have no fields
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return secretField(t.Elem(), secrets, seen)
	case reflect.Struct:
		for sf := range t.Fields() {
			tag := sf.Tag.Get("json")
			if tag == "-" || (!sf.IsExported() && !sf.Anonymous) {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			// An untagged embedded struct has no JSON name of its own.
			if name == "" && (!sf.Anonymous || (sf.Type.Kind() != reflect.Struct && sf.Type.Kind() != reflect.Pointer)) {
				name = sf.Name
			}
			if name != "" && slices.ContainsFunc(secrets, func(s string) bool { return strings.EqualFold(s, name) }) {
				return name
			}
			if found := secretField(sf.Type, secrets, seen); found != "" {
				return found
			}
		}
	}
	return ""
}
