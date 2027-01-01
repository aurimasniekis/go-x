package document

import (
	"encoding"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Shape says what a document may hold at one place. It is derived from the Go
// type the document is decoded into, so that the problems reported and the
// JSON Schema exported cannot differ from it. The zero Kind is anything.
type Shape struct {
	Kind   Kind
	Fields map[string]*Shape // an object with these members only
	Items  *Shape            // the elements of an array, or the values of a map
	// What the Go type cannot say, added by the annotate function of ShapeOf.
	Required    []string
	Enum        []string
	Const       string
	Pattern     string
	Format      string
	Description string
	NonEmpty    bool
	Integer     bool
}

// ShapeOf derives the shape of t. annotate is called once for every struct with
// its shape.
func ShapeOf(t reflect.Type, annotate func(reflect.Type, *Shape)) *Shape {
	return shapeOf(t, annotate, map[reflect.Type]*Shape{})
}

func shapeOf(t reflect.Type, annotate func(reflect.Type, *Shape), seen map[reflect.Type]*Shape) *Shape {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == reflect.TypeFor[time.Time]():
		return &Shape{Kind: String, Format: "date-time"}
	case t.Implements(reflect.TypeFor[encoding.TextMarshaler]()):
		return &Shape{Kind: String}
	}
	switch t.Kind() {
	case reflect.Bool:
		return &Shape{Kind: Boolean}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &Shape{Kind: Number, Integer: true}
	case reflect.Float32, reflect.Float64:
		return &Shape{Kind: Number}
	case reflect.String:
		return &Shape{Kind: String}
	case reflect.Slice:
		return &Shape{Kind: Array, Items: shapeOf(t.Elem(), annotate, seen)}
	case reflect.Map:
		return &Shape{Kind: Object, Items: shapeOf(t.Elem(), annotate, seen)}
	case reflect.Struct:
		if s, ok := seen[t]; ok {
			return s
		}
		s := &Shape{Kind: Object, Fields: map[string]*Shape{}}
		seen[t] = s
		for f := range t.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			s.Fields[name] = shapeOf(f.Type, annotate, seen)
		}
		annotate(t, s)
		return s
	default:
		return &Shape{}
	}
}

func kindName(k Kind) string {
	return map[Kind]string{
		Object: "an object", Array: "a list", String: "a string", Number: "a number", Boolean: "a boolean", Null: "null",
	}[k]
}

// Check lists where the tree differs from the shape. nulls says that the
// document is one Unmarshal reads, which accepts null and keeps every number
// as written.
func (t *Tree) Check(s *Shape, nulls bool) []Problem {
	if t == nil || t.Root == nil {
		return nil
	}
	c := &checker{nulls: nulls}
	c.check(s, t.Root, nil, t.Root.Line, t.Root.Column)
	return c.problems
}

func isTime(s string) bool {
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

type checker struct {
	nulls    bool
	problems list
}

// check compares n with s. line and column are of the name of n.
func (c *checker) check(s *Shape, n *Node, path *Place, line, column int) {
	if c.problems.full() || n.Kind == 0 {
		return
	}
	if n.Kind == Null {
		if !c.nulls {
			c.problems.addAt(line, column, path, "null is not a value; leave the key out")
		}
		return
	}
	if s.Kind != 0 && s.Kind != n.Kind {
		c.problems.addAt(n.Line, n.Column, path, "this is "+kindName(n.Kind)+", not "+kindName(s.Kind))
		return
	}
	switch n.Kind { //nolint:exhaustive // the others have nothing more to check
	case Object:
		c.object(s, n, path)
	case Array:
		items := s.Items
		if items == nil {
			items = &Shape{}
		}
		for i, e := range n.Elements {
			at := path.Item(i)
			c.check(items, e, &at, e.Line, e.Column)
		}
	case String:
		switch {
		case s.Const != "" && n.Text != s.Const:
			c.problems.addAt(n.Line, n.Column, path, "this must be "+strconv.Quote(s.Const))
		case s.Enum != nil && !slices.Contains(s.Enum, n.Text):
			named := slices.DeleteFunc(slices.Clone(s.Enum), func(v string) bool { return v == "" })
			c.problems.addAt(n.Line, n.Column, path, "this must be one of "+strings.Join(named, ", "))
		case s.Format == "date-time" && !isTime(n.Text):
			c.problems.addAt(n.Line, n.Column, path, "this is not an RFC 3339 time")
		case s.NonEmpty && n.Text == "":
			c.problems.addAt(line, column, path, "this must not be empty")
		}
	case Number:
		switch {
		case s.Integer && !n.Integer:
			c.problems.addAt(n.Line, n.Column, path, "this must be an integer")
		case !c.nulls && outOfRange(n):
			c.problems.addAt(n.Line, n.Column, path, "this number is out of range")
		}
	}
}

// outOfRange says that a number has no value of the type that holds it. A
// YAML tree keeps no numbers: its reader refuses these itself.
func outOfRange(n *Node) bool {
	if n.Text == "" {
		return false
	}
	var err error
	if n.Integer {
		_, err = strconv.ParseInt(n.Text, 10, 64)
	} else {
		_, err = strconv.ParseFloat(n.Text, 64)
	}
	return err != nil
}

func (c *checker) object(s *Shape, n *Node, path *Place) {
	for _, m := range n.Members {
		at := path.Member(m.Name)
		child := s.Items
		if s.Fields != nil {
			if child = s.Fields[m.Name]; child == nil {
				if !c.problems.full() {
					c.problems.addAt(m.Line, m.Column, &at, "unknown member "+strconv.Quote(m.Name))
				}
				continue
			}
		}
		if child == nil {
			child = &Shape{}
		}
		c.check(child, m.Value, &at, m.Line, m.Column)
	}
	for _, required := range s.Required {
		if n.Member(required) == nil {
			c.problems.addAt(n.Line, n.Column, path, strconv.Quote(required)+" is required")
		}
	}
}

// JSONSchema returns the shape as the members of a JSON Schema. The shape must
// not be recursive.
func (s *Shape) JSONSchema(nulls bool) map[string]any {
	out := map[string]any{}
	names := map[Kind]string{Object: "object", Array: "array", String: "string", Number: "number", Boolean: "boolean"}
	switch {
	case s.Integer:
		out["type"] = "integer"
	case s.Kind != 0:
		out["type"] = names[s.Kind]
	case !nulls:
		out["not"] = map[string]any{"type": "null"}
	}
	for key, value := range map[string]string{
		"description": s.Description, "const": s.Const, "pattern": s.Pattern, "format": s.Format,
	} {
		if value != "" {
			out[key] = value
		}
	}
	if s.Enum != nil {
		out["enum"] = s.Enum
	}
	if s.Fields != nil {
		properties := map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(s.Fields)) {
			properties[name] = s.Fields[name].JSONSchema(nulls)
		}
		out["properties"], out["additionalProperties"] = properties, false
	}
	if s.Items != nil {
		if s.Kind == Array {
			out["items"] = s.Items.JSONSchema(nulls)
		} else {
			out["additionalProperties"] = s.Items.JSONSchema(nulls)
		}
	}
	if s.Required != nil {
		out["required"] = s.Required
	}
	if s.NonEmpty {
		out[map[Kind]string{String: "minLength", Array: "minItems"}[s.Kind]] = 1
	}
	return out
}
