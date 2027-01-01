package policy

import (
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"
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
}

// Dynamic returns the schema that accepts any object. Nothing is checked
// before evaluation: a misspelled name is only found when a rule reads it. Do
// not use it for security decisions.
func Dynamic() *Schema { return &Schema{Type: TypeObject, Open: true} }

const maxSchemaDepth = 32

// ParseSchema decodes the JSON form of a Schema. Unknown fields and duplicate
// keys are refused. Errors wrap ErrInvalidSchema.
func ParseSchema(data []byte) (*Schema, error) {
	var s Schema
	if err := jsonv2.Unmarshal(data, &s, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	return s.clone("schema", 0)
}

// clone validates and copies a schema.
func (s *Schema) clone(at string, depth int) (*Schema, error) {
	fail := func(msg string) (*Schema, error) {
		return nil, fmt.Errorf("%w: %s: %s", ErrInvalidSchema, at, msg)
	}
	switch {
	case s == nil:
		return fail("is nil")
	case depth > maxSchemaDepth:
		return fail("nested too deeply, or cyclic")
	case s.MaxLength < 0 || s.MaxLength > 1<<30:
		return fail("max_length is out of range")
	case s.MaxItems < 0:
		return fail("max_items is out of range")
	case s.MaxItems > 0 && s.Type != TypeList:
		return fail("only a list has max_items")
	}
	out := *s
	if out.Type == "" {
		out.Type = TypeAny
	}
	switch out.Type {
	case TypeAny, TypeString, TypeInt, TypeFloat, TypeBool, TypeTime, TypeObject, TypeList:
	default:
		return fail(fmt.Sprintf("unknown type %q", out.Type))
	}
	if (out.Fields != nil || out.Open) && out.Type != TypeObject {
		return fail("only an object has fields or is open")
	}
	if out.Items != nil && out.Type != TypeList && !out.Open {
		return fail("only a list or an open object has items")
	}
	if s.Fields != nil {
		out.Fields = make(map[string]*Schema, len(s.Fields))
		for name, f := range s.Fields {
			c, err := f.clone(at+"."+name, depth+1)
			if err != nil {
				return nil, err
			}
			out.Fields[name] = c
		}
	}
	if s.Items != nil {
		c, err := s.Items.clone(at+".items", depth+1)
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
// its fields. A map with string keys is an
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
