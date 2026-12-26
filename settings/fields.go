package settings

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/aurimasniekis/go-x/redact"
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
		// encoding/json writes an unexported embedded struct that has a tag
		// name, but this function could not tell it from an unexported field.
		if sf.Anonymous && !sf.IsExported() && name != "" && indirect(sf.Type).Kind() == reflect.Struct {
			return nil, fmt.Errorf("%w: field %s: an unexported embedded struct with a JSON name is not supported",
				ErrInvalidOption, sf.Name)
		}
		if !sf.IsExported() {
			continue
		}
		// encoding/json uses another name than the tag says for these.
		if !validTagName(name) {
			return nil, fmt.Errorf("%w: field %s: the JSON name has characters that are not supported",
				ErrInvalidOption, sf.Name)
		}
		if name == "" {
			name = sf.Name
		}
		out = append(out, field{name: name, omittable: slices.Contains(opts, "omitempty") || slices.Contains(opts, "omitzero")})
	}
	return out, nil
}

func indirect(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		return t.Elem()
	}
	return t
}

// validTagName reports whether name, which may be empty, holds only the
// characters encoding/json has always accepted in a tag name.
func validTagName(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r)
	})
}

// lossy reports whether t, at any depth, holds a type that does not survive
// encoding: a type of the redact package, which encodes as a placeholder, or a
// SecretChange.
func lossy(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	redactPath := reflect.TypeFor[redact.Secret[string]]().PkgPath()
	change := reflect.TypeFor[SecretChange]()
	if t == change || t.PkgPath() == redactPath {
		return true
	}
	switch t.Kind() { //nolint:exhaustive // other kinds hold no other type
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		// Neither type is comparable, so a map key cannot hold one.
		return lossy(t.Elem(), seen)
	case reflect.Struct:
		for sf := range t.Fields() {
			// A type defined from a redact type or SecretChange keeps only
			// their unexported fields.
			if sf.PkgPath == redactPath || sf.PkgPath == change.PkgPath() {
				return true
			}
			if sf.Tag.Get("json") == "-" || (!sf.IsExported() && !sf.Anonymous) {
				continue
			}
			if lossy(sf.Type, seen) {
				return true
			}
		}
	}
	return false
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
