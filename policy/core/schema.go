package policy

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

// Type is the kind of value a [Schema] describes.
type Type string

// The types. The empty Type is TypeAny.
const (
	TypeAny    Type = "any" // no static checks below
	TypeObject Type = "object"
	TypeList   Type = "list"
	TypeString Type = "string"
	TypeInt    Type = "int"
	TypeFloat  Type = "float"
	TypeBool   Type = "bool"
	TypeTime   Type = "time" // a time.Time, or an RFC 3339 string in the input
)

// Schema describes the input of a program, or the parameters of a result or
// obligation type. It is not JSON Schema. A Schema must not change while it is
// in use by New, Compile or SchemaOf; they copy what they keep.
type Schema struct {
	Type Type `json:"type,omitempty"`
	// Fields are the declared members of an object.
	Fields map[string]*Schema `json:"fields,omitempty"`
	// Items describes the elements of a list, or the values of the undeclared
	// members of an open object. Nil means any.
	Items *Schema `json:"items,omitempty"`
	// Open accepts members of an object that Fields does not declare.
	Open bool `json:"open,omitzero"`
	// Required says the member must be present in its object.
	Required bool `json:"required,omitzero"`
	// Sensitive keeps the value, and everything under it, out of traces.
	Sensitive bool `json:"sensitive,omitzero"`
	// MaxLength is the longest string in bytes; 0 means Limits.MaxString. A
	// larger one raises the charge of every string operation of the program.
	MaxLength int `json:"max_length,omitzero"`
	// MaxItems bounds a list below Limits.MaxItems; 0, or anything larger,
	// means that limit. It also lowers the cost of loops over the list.
	MaxItems int `json:"max_items,omitzero"`
	// Description says for policy authors what the value is. It changes nothing
	// about what is accepted.
	Description string `json:"description,omitempty"`
}

// Dynamic returns the schema that accepts any object. Nothing is checked
// before evaluation: a misspelled name is only found when a rule reads it. Do
// not use it for security decisions.
func Dynamic() *Schema { return &Schema{Type: TypeObject, Open: true} }

const maxSchemaDepth = 32

// ParseSchema decodes the JSON form of a Schema. Unknown fields and duplicate
// keys are refused. Errors wrap ErrInvalidSchema.
func ParseSchema(data []byte) (*Schema, error) {
	s, err := decodeSchema(data)
	if err != nil {
		tree, found := document.JSONTree(data)
		return nil, invalidSchema(err, tree, found, data)
	}
	return s, nil
}

// wrong says what is wrong with s itself, at that depth, or "".
func (s *Schema) wrong(depth int) string {
	switch {
	case s == nil:
		return "is nil"
	case depth > maxSchemaDepth:
		return "nested too deeply, or cyclic"
	case s.MaxLength < 0 || s.MaxLength > 1<<30:
		return "max_length is out of range"
	case s.MaxItems < 0:
		return "max_items is out of range"
	case s.MaxItems > 0 && s.Type != TypeList:
		return "only a list has max_items"
	}
	kind := s.Type
	if kind == "" {
		kind = TypeAny
	}
	switch kind {
	case TypeAny, TypeString, TypeInt, TypeFloat, TypeBool, TypeTime, TypeObject, TypeList:
	default:
		return fmt.Sprintf("unknown type %q", kind)
	}
	if (s.Fields != nil || s.Open) && kind != TypeObject {
		return "only an object has fields or is open"
	}
	if s.Items != nil && kind != TypeList && !s.Open {
		return "only a list or an open object has items"
	}
	return ""
}

// schemaPath names a schema below another one. The name is written only for
// an error: writing it for every schema costs the square of the input.
type schemaPath struct {
	up   *schemaPath
	name string
}

func (p *schemaPath) String() string {
	var parts []string
	for ; p != nil; p = p.up {
		parts = append(parts, p.name)
	}
	slices.Reverse(parts)
	return strings.Join(parts, ".")
}

// clone validates and copies a schema.
func (s *Schema) clone(at string, depth int) (*Schema, error) {
	return s.copyAt(&schemaPath{name: at}, depth)
}

func (s *Schema) copyAt(at *schemaPath, depth int) (*Schema, error) {
	if message := s.wrong(depth); message != "" {
		return nil, fmt.Errorf("%w: %s: %s", ErrInvalidSchema, at, message)
	}
	out := *s
	if out.Type == "" {
		out.Type = TypeAny
	}
	if s.Fields != nil {
		out.Fields = make(map[string]*Schema, len(s.Fields))
		for name, f := range s.Fields {
			c, err := f.copyAt(&schemaPath{up: at, name: name}, depth+1)
			if err != nil {
				return nil, err
			}
			out.Fields[name] = c
		}
	}
	if s.Items != nil {
		c, err := s.Items.copyAt(&schemaPath{up: at, name: "items"}, depth+1)
		if err != nil {
			return nil, err
		}
		out.Items = c
	}
	return &out, nil
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// usableName reports whether name can be a variable or a function: it is no
// word of the expression language or of the engine.
func usableName(name string) bool {
	switch name {
	case "true", "false", "nil", "not", "and", "or", "in", "matches", "contains",
		"startsWith", "endsWith", "let", "if", "else", "now", "params":
		return false
	}
	return identifier.MatchString(name) && !strings.HasPrefix(name, "__")
}

func timeType() reflect.Type          { return reflect.TypeFor[time.Time]() }
func textMarshalerType() reflect.Type { return reflect.TypeFor[encoding.TextMarshaler]() }
func jsonMarshalerType() reflect.Type { return reflect.TypeFor[json.Marshaler]() }

// SchemaOf derives a schema from the type T, a struct or a pointer to one,
// following its json tags. A field is required unless it is a pointer or has
// omitempty or omitzero; the tag `policy:"..."` takes a comma separated list of
// required, optional, sensitive, max=<bytes> for the strings of the field and
// items=<count> for a list. An embedded struct takes only sensitive, for all
// its fields. The tag `policydoc:"..."` is the description of a field. A map with string keys is an
// open object, an interface is any, a time.Time is a time and a
// encoding.TextMarshaler is a string. Errors wrap ErrInvalidSchema.
func SchemaOf[T any]() (*Schema, error) {
	t := reflect.TypeFor[T]()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == timeType() {
		return nil, fmt.Errorf("%w: %s is not a struct", ErrInvalidSchema, t)
	}
	return schemaOf(t, map[reflect.Type]bool{})
}

func schemaOf(t reflect.Type, seen map[reflect.Type]bool) (*Schema, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fail := func(msg string) (*Schema, error) {
		return nil, fmt.Errorf("%w: %s %s", ErrInvalidSchema, t, msg)
	}
	switch {
	case t == timeType():
		return &Schema{Type: TypeTime}, nil
	case t.Implements(textMarshalerType()) || reflect.PointerTo(t).Implements(textMarshalerType()):
		return &Schema{Type: TypeString}, nil
	case t.Implements(jsonMarshalerType()) || reflect.PointerTo(t).Implements(jsonMarshalerType()):
		return fail("has its own JSON form")
	}
	switch t.Kind() { //nolint:exhaustive // the other kinds are handled below
	case reflect.Bool:
		return &Schema{Type: TypeBool}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &Schema{Type: TypeInt}, nil
	case reflect.Float32, reflect.Float64:
		return &Schema{Type: TypeFloat}, nil
	case reflect.String:
		return &Schema{Type: TypeString}, nil
	case reflect.Interface:
		return &Schema{Type: TypeAny}, nil
	}
	if seen[t] {
		return fail("is recursive")
	}
	seen[t] = true
	defer delete(seen, t)
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return fail("holds bytes, which are not supported")
		}
		items, err := schemaOf(t.Elem(), seen)
		if err != nil {
			return nil, err
		}
		return &Schema{Type: TypeList, Items: items}, nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fail("has keys that are not strings")
		}
		items, err := schemaOf(t.Elem(), seen)
		if err != nil {
			return nil, err
		}
		return &Schema{Type: TypeObject, Open: true, Items: items}, nil
	case reflect.Struct:
		fields, err := structFields(t)
		if err != nil {
			return nil, err
		}
		s := &Schema{Type: TypeObject, Fields: make(map[string]*Schema, len(fields))}
		for _, f := range fields {
			c, err := schemaOf(f.typ, seen)
			if err != nil {
				return nil, err
			}
			c.Required = f.required
			c.Sensitive = f.sensitive
			c.Description = f.description
			if f.maxItems > 0 {
				if c.Type != TypeList {
					return nil, fmt.Errorf("%w: %s.%s: items is for lists", ErrInvalidSchema, t, f.name)
				}
				c.MaxItems = f.maxItems
			}
			c.MaxLength = f.maxLength
			// On a list or a map the tag bounds the strings in it.
			if f.maxLength > 0 && c.Items != nil {
				c.MaxLength, c.Items.MaxLength = 0, f.maxLength
			}
			s.Fields[f.name] = c
		}
		return s, nil
	default:
		return fail("is not supported")
	}
}
