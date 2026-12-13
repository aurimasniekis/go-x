package config

import (
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Field describes one key of a configuration type: a field that is not a
// group (a plain struct whose fields are keys of their own).
type Field struct {
	// Key is the dotted YAML key, for example "http.addr".
	Key string
	// Env is the environment variable that sets the key, for example
	// "APP_HTTP_ADDR", or "" when the key has none: no prefix, an env:"-"
	// tag, or a type that has no text form (a list of structs, say). A
	// secret can also be set through Env + "_FILE".
	Env string
	// Type is a readable name of the type: "string", "integer", "duration",
	// "list of string", "secret", or the Go type for others.
	Type string
	// Default is the default tag, in environment syntax; "" when none.
	Default string
	// Description is the desc tag.
	Description string
	// Secret reports whether the key is a [Secret] (or *Secret).
	Secret bool

	index  []int
	typ    reflect.Type
	parses bool // has a text form: env, flags and defaults work
}

// Fields lists the keys of the configuration type T in declaration order,
// with the environment variables that set them under prefix ("" for none;
// see [Options.Prefix]). It returns an error wrapping [ErrSchema] when T
// cannot be used with [Load].
func Fields[T any](prefix string) ([]Field, error) {
	s, err := buildSchema(reflect.TypeFor[T](), prefix)
	if err != nil {
		return nil, err
	}
	out := make([]Field, len(s.fields))
	for i, f := range s.fields {
		out[i] = *f
	}
	return out, nil
}

// node is one entry of the schema tree: a group (field == nil) or a key.
type node struct {
	name     string
	desc     string
	field    *Field
	children []*node
}

type schema struct {
	prefix string
	nodes  []*node
	fields []*Field
	byKey  map[string]*Field
	byEnv  map[string]string
}

// normalizePrefix appends "_" to a non-empty prefix that lacks it.
func normalizePrefix(prefix string) (string, error) {
	if prefix == "" {
		return "", nil
	}
	if !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}
	if !validEnvName(prefix) {
		return "", fmt.Errorf("%w: prefix %s is not a valid variable name", ErrSchema, quote(prefix))
	}
	return prefix, nil
}

func buildSchema(t reflect.Type, prefix string) (*schema, error) {
	p, err := normalizePrefix(prefix)
	if err != nil {
		return nil, err
	}
	if t.Kind() != reflect.Struct || !isGroup(t) {
		return nil, fmt.Errorf("%w: %s is not a plain struct type", ErrSchema, t)
	}
	s := &schema{prefix: p, byKey: map[string]*Field{}, byEnv: map[string]string{}}
	s.nodes, err = s.group(t, "", nil)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (s *schema) group(t reflect.Type, keyPrefix string, index []int) ([]*node, error) {
	sfs, err := structFields(t)
	if err != nil {
		return nil, err
	}
	nodes := make([]*node, 0, len(sfs))
	for i := range sfs {
		sf := &sfs[i]
		key := keyPrefix + sf.name
		idx := append(slices.Clone(index), sf.index...)
		desc := sf.field.Tag.Get("desc")
		if isGroup(sf.field.Type) {
			if _, ok := sf.field.Tag.Lookup("default"); ok {
				return nil, fmt.Errorf("%w: %s: a group has no default", ErrSchema, key)
			}
			if _, ok := sf.field.Tag.Lookup("env"); ok {
				return nil, fmt.Errorf("%w: %s: a group has no env tag", ErrSchema, key)
			}
			kids, err := s.group(sf.field.Type, key+".", idx)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, &node{name: sf.name, desc: desc, children: kids})
			continue
		}
		f, err := s.leaf(&sf.field, key, desc, idx)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, &node{name: sf.name, desc: desc, field: f})
	}
	return nodes, nil
}

func (s *schema) leaf(sf *reflect.StructField, key, desc string, idx []int) (*Field, error) {
	t := sf.Type
	f := &Field{
		Key: key, Type: typeName(t), Default: sf.Tag.Get("default"), Description: desc,
		Secret: isSecret(t) || t.Kind() == reflect.Pointer && isSecret(t.Elem()),
		index:  idx, typ: t, parses: canParse(t),
	}
	envTag, hasEnv := sf.Tag.Lookup("env")
	if hasEnv && envTag != "-" && !f.parses {
		return nil, fmt.Errorf("%w: %s: type %s has no text form for an env tag", ErrSchema, key, t)
	}
	if s.prefix != "" && f.parses && envTag != "-" {
		suffix := envTag
		if suffix == "" {
			suffix = strings.NewReplacer(".", "_", "-", "_").Replace(strings.ToUpper(key))
		}
		f.Env = s.prefix + suffix
		if !validEnvName(f.Env) {
			return nil, fmt.Errorf("%w: %s: variable %s is not a valid name; set an env tag", ErrSchema, key, quote(f.Env))
		}
		names := []string{f.Env}
		if f.Secret {
			names = append(names, f.Env+"_FILE")
		}
		for _, name := range names {
			if other, dup := s.byEnv[name]; dup {
				return nil, fmt.Errorf("%w: %s and %s both use variable %s", ErrSchema, other, key, name)
			}
			s.byEnv[name] = key
		}
	}
	if f.Default != "" {
		switch {
		case f.Secret:
			return nil, fmt.Errorf("%w: %s: a secret has no default", ErrSchema, key)
		case !f.parses:
			return nil, fmt.Errorf("%w: %s: type %s has no text form for a default", ErrSchema, key, t)
		}
		if err := setString(reflect.New(t).Elem(), f.Default); err != nil {
			return nil, fmt.Errorf("%w: %s: default: %w", ErrSchema, key, err)
		}
	}
	if _, dup := s.byKey[key]; dup {
		return nil, fmt.Errorf("%w: duplicate key %s", ErrSchema, key)
	}
	s.byKey[key] = f
	s.fields = append(s.fields, f)
	return f, nil
}

// structField is one YAML key of a struct type, after inlining.
type structField struct {
	name  string
	index []int
	field reflect.StructField
}

// structFields lists the YAML keys of struct type t the way yaml.v3 names
// them: the yaml tag name, or the lower-cased field name; "-" skips a field;
// ",inline" merges a struct field's keys into t's.
func structFields(t reflect.Type) ([]structField, error) {
	var out []structField
	seen := map[string]bool{}
	var walk func(t reflect.Type, index []int) error
	walk = func(t reflect.Type, index []int) error {
		for i := range t.NumField() {
			sf := t.Field(i)
			name, opts, _ := strings.Cut(sf.Tag.Get("yaml"), ",")
			inline := slices.Contains(strings.Split(opts, ","), "inline")
			if skip := !sf.IsExported() && (!sf.Anonymous || !inline); skip || name == "-" && opts == "" {
				continue
			}
			idx := append(slices.Clone(index), i)
			if inline {
				if !isGroup(sf.Type) {
					return fmt.Errorf("%w: %s.%s: inline needs a plain struct", ErrSchema, t, sf.Name)
				}
				if err := walk(sf.Type, idx); err != nil {
					return err
				}
				continue
			}
			if name == "" {
				name = strings.ToLower(sf.Name)
			}
			if strings.Contains(name, ".") {
				return fmt.Errorf("%w: %s.%s: key %s contains a dot", ErrSchema, t, sf.Name, quote(name))
			}
			if seen[name] {
				return fmt.Errorf("%w: %s: duplicate key %s", ErrSchema, t, quote(name))
			}
			seen[name] = true
			out = append(out, structField{name: name, index: idx, field: sf})
		}
		return nil
	}
	return out, walk(t, nil)
}

func isSecret(t reflect.Type) bool { return t == reflect.TypeFor[Secret]() }

func isStdDuration(t reflect.Type) bool { return t == reflect.TypeFor[time.Duration]() }

func implementsText(t reflect.Type) bool {
	return reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

func implementsYAML(t reflect.Type) bool {
	return reflect.PointerTo(t).Implements(reflect.TypeFor[yaml.Unmarshaler]())
}

// isGroup reports whether t is a plain struct whose fields are keys.
func isGroup(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && !isSecret(t) && !implementsText(t) && !implementsYAML(t)
}

// isBytes reports whether t is a byte slice, read as a string.
func isBytes(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && !implementsText(t.Elem())
}

// parsesScalar reports whether one value of t has a text form.
func parsesScalar(t reflect.Type) bool {
	if isSecret(t) {
		return false
	}
	if isStdDuration(t) || implementsText(t) {
		return true
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// canParse reports whether a leaf of type t can be set from a string
// (environment, flags, defaults).
func canParse(t reflect.Type) bool {
	switch {
	case isSecret(t), parsesScalar(t), isBytes(t):
		return true
	case t.Kind() == reflect.Pointer:
		e := t.Elem()
		return isSecret(e) || e.Kind() != reflect.Pointer && parsesScalar(e)
	case t.Kind() == reflect.Slice:
		return parsesScalar(t.Elem())
	case t.Kind() == reflect.Map:
		return t.Key().Kind() == reflect.String && parsesScalar(t.Elem())
	default:
		return false
	}
}

// typeName returns the documentation name of t.
func typeName(t reflect.Type) string {
	switch {
	case isSecret(t):
		return "secret"
	case isStdDuration(t), t == reflect.TypeFor[Duration]():
		return "duration"
	case t == reflect.TypeFor[ByteSize]():
		return "byte size"
	case t.Kind() == reflect.Pointer:
		return typeName(t.Elem())
	case implementsText(t), implementsYAML(t):
		return t.String()
	case isBytes(t):
		return "string"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "list of " + typeName(t.Elem())
	case reflect.Map:
		return "map of " + typeName(t.Elem())
	case reflect.Struct:
		return "object"
	case reflect.Interface:
		return "any"
	default:
		return t.String()
	}
}
