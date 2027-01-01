package policy

import (
	"encoding"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// maxExact is the largest magnitude a float64 holds exactly for every integer.
const maxExact = 1 << 53

// converter turns Go values into the plain data expressions see: bool, int,
// float64, string, time.Time, []any and map[string]any. Its errors name the
// path of a value and never the value.
type converter struct {
	limits Limits
	size   int
}

type valuePath struct {
	parent *valuePath
	name   string
	hidden bool // below a sensitive schema: keys are not shown
}

func (p *valuePath) String() string {
	var parts []string
	for ; p != nil; p = p.parent {
		parts = append(parts, p.name)
	}
	slices.Reverse(parts)
	return strings.Join(parts, ".")
}

func (p *valuePath) child(name string, sensitive bool) *valuePath {
	hidden := sensitive || (p != nil && p.hidden)
	return &valuePath{parent: p, name: name, hidden: hidden}
}

func (p *valuePath) key(name string) *valuePath {
	if p != nil && p.hidden || len(name) > 64 {
		name = "[key]"
	}
	return p.child(name, false)
}

func invalid(at *valuePath, format string, args ...any) error {
	name := at.String()
	if name == "" {
		name = "input"
	}
	return fmt.Errorf("%w: %s: %s", ErrInvalidInput, name, fmt.Sprintf(format, args...))
}

func (c *converter) grow(at *valuePath, n int) error {
	c.size += n
	if c.size > c.limits.MaxInputBytes {
		return invalid(at, "input is over %d bytes", c.limits.MaxInputBytes)
	}
	return nil
}

func anySchema() *Schema { return &Schema{Type: TypeAny} }

// value converts v. It returns nil for an absent value.
func (c *converter) value(v reflect.Value, s *Schema, at *valuePath, depth int) (any, error) {
	var absent any
	if s == nil {
		s = anySchema()
	}
	if depth > c.limits.MaxInputDepth {
		return nil, invalid(at, "nested deeper than %d", c.limits.MaxInputDepth)
	}
	for v.IsValid() && (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) {
		if v.IsNil() {
			return absent, nil
		}
		if v.Kind() == reflect.Pointer && v.Type().Elem() != timeType() && v.Type().Implements(textMarshalerType()) {
			break
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return absent, nil
	}
	if err := c.grow(at, 8); err != nil {
		return nil, err
	}
	t := v.Type()
	switch {
	case t == timeType():
		tm, ok := reflect.TypeAssert[time.Time](v)
		if !ok || (s.Type != TypeTime && s.Type != TypeAny) {
			return nil, invalid(at, "is a time, not %s", s.Type)
		}
		return tm.UTC().Round(0), nil
	case t == reflect.TypeFor[json.Number]():
		return c.number(v.String(), s, at)
	case t.Implements(textMarshalerType()) || v.CanAddr() && reflect.PointerTo(t).Implements(textMarshalerType()):
		if !t.Implements(textMarshalerType()) {
			v = v.Addr()
		}
		m, ok := reflect.TypeAssert[encoding.TextMarshaler](v)
		if !ok {
			return nil, invalid(at, "cannot be read")
		}
		b, err := m.MarshalText()
		if err != nil {
			return nil, invalid(at, "cannot be encoded as text")
		}
		return c.text(string(b), s, at)
	case t.Implements(jsonMarshalerType()):
		return nil, invalid(at, "type %s has its own JSON form", t)
	}
	switch v.Kind() {
	case reflect.Bool:
		if s.Type != TypeBool && s.Type != TypeAny {
			return nil, invalid(at, "is a bool, not %s", s.Type)
		}
		return v.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return c.integer(v.Int(), s, at)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := v.Uint()
		if u > math.MaxInt {
			return nil, invalid(at, "number is out of range")
		}
		return c.integer(int64(u), s, at)
	case reflect.Float32, reflect.Float64:
		return c.float(v.Float(), s, at)
	case reflect.String:
		return c.text(v.String(), s, at)
	case reflect.Slice, reflect.Array:
		return c.list(v, s, at, depth)
	case reflect.Map:
		return c.object(v, s, at, depth)
	case reflect.Struct:
		return c.structure(v, s, at, depth)
	default:
		return nil, invalid(at, "type %s is not supported", t)
	}
}

func (c *converter) number(n string, s *Schema, at *valuePath) (any, error) {
	num := json.Number(n)
	if i, err := num.Int64(); err == nil {
		return c.integer(i, s, at)
	}
	f, err := num.Float64()
	if err != nil {
		return nil, invalid(at, "is not a number")
	}
	return c.float(f, s, at)
}

func (c *converter) integer(i int64, s *Schema, at *valuePath) (any, error) {
	switch s.Type {
	case TypeInt, TypeAny:
		return int(i), nil
	case TypeFloat:
		return float64(i), nil
	default:
		return nil, invalid(at, "is a number, not %s", s.Type)
	}
}

func (c *converter) float(f float64, s *Schema, at *valuePath) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, invalid(at, "number is not finite")
	}
	switch s.Type {
	case TypeFloat, TypeAny:
		return f, nil
	case TypeInt:
		if f != math.Trunc(f) || math.Abs(f) >= maxExact {
			return nil, invalid(at, "is not an exact integer")
		}
		return int(f), nil
	default:
		return nil, invalid(at, "is a number, not %s", s.Type)
	}
}

func (c *converter) text(str string, s *Schema, at *valuePath) (any, error) {
	limit := c.limits.MaxString
	if s.MaxLength > 0 {
		limit = s.MaxLength
	}
	if len(str) > limit {
		return nil, invalid(at, "string is over %d bytes", limit)
	}
	if !utf8.ValidString(str) {
		return nil, invalid(at, "string is not UTF-8")
	}
	if err := c.grow(at, len(str)); err != nil {
		return nil, err
	}
	switch s.Type {
	case TypeString, TypeAny:
		return str, nil
	case TypeTime:
		t, err := time.Parse(time.RFC3339Nano, str)
		if err != nil {
			return nil, invalid(at, "is not an RFC 3339 time")
		}
		return t.UTC(), nil
	default:
		return nil, invalid(at, "is a string, not %s", s.Type)
	}
}

func (c *converter) list(v reflect.Value, s *Schema, at *valuePath, depth int) (any, error) {
	if s.Type != TypeList && s.Type != TypeAny {
		return nil, invalid(at, "is a list, not %s", s.Type)
	}
	if v.Type().Elem().Kind() == reflect.Uint8 {
		return nil, invalid(at, "bytes are not supported")
	}
	limit := c.limits.MaxItems
	if s.MaxItems > 0 {
		limit = min(limit, s.MaxItems)
	}
	if v.Len() > limit {
		return nil, invalid(at, "list has more than %d items", limit)
	}
	items := s.Items
	if items == nil {
		items = anySchema()
	}
	out := make([]any, v.Len())
	for i := range out {
		p := at.child("[item]", items.Sensitive)
		x, err := c.value(v.Index(i), items, p, depth+1)
		if err != nil {
			return nil, err
		}
		if x == nil {
			return nil, invalid(p, "a list item is null")
		}
		out[i] = x
	}
	return out, nil
}

func (c *converter) object(v reflect.Value, s *Schema, at *valuePath, depth int) (any, error) {
	if s.Type != TypeObject && s.Type != TypeAny {
		return nil, invalid(at, "is an object, not %s", s.Type)
	}
	if v.Type().Key().Kind() != reflect.String {
		return nil, invalid(at, "has keys that are not strings")
	}
	if v.Len() > c.limits.MaxItems && v.Len() > len(s.Fields) {
		return nil, invalid(at, "object has more than %d members", c.limits.MaxItems)
	}
	out := make(map[string]any, v.Len())
	keys := v.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
	for _, k := range keys {
		if err := c.member(out, k.String(), v.MapIndex(k), s, at, depth); err != nil {
			return nil, err
		}
	}
	return out, c.required(out, s, at)
}

func (c *converter) member(out map[string]any, name string, v reflect.Value, s *Schema, at *valuePath, depth int) error {
	f, declared := s.Fields[name]
	var p *valuePath
	switch {
	case declared:
		p = at.child(name, f.Sensitive)
	case s.Type == TypeObject && !s.Open:
		return invalid(at.key(name), "undeclared field")
	default:
		f = s.Items
		if f == nil {
			f = anySchema()
		}
		p = at.key(name)
		p.hidden = p.hidden || f.Sensitive
		if len(name) > c.limits.MaxString || !utf8.ValidString(name) {
			return invalid(p, "key is too long or not UTF-8")
		}
	}
	if err := c.grow(p, len(name)); err != nil {
		return err
	}
	x, err := c.value(v, f, p, depth+1)
	if err != nil {
		return err
	}
	if x != nil {
		out[name] = x
	}
	return nil
}

func (c *converter) required(out map[string]any, s *Schema, at *valuePath) error {
	var missing []string
	for name, f := range s.Fields {
		if _, ok := out[name]; !ok && f.Required {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return invalid(at.child(missing[0], false), "required field is missing")
	}
	return nil
}

func (c *converter) structure(v reflect.Value, s *Schema, at *valuePath, depth int) (any, error) {
	if s.Type != TypeObject && s.Type != TypeAny {
		return nil, invalid(at, "is an object, not %s", s.Type)
	}
	fields, err := structFields(v.Type())
	if err != nil {
		return nil, invalid(at, "type %s cannot be read", v.Type())
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		x, err := v.FieldByIndexErr(f.index)
		if err != nil {
			continue // a nil embedded pointer
		}
		if f.omitEmpty && isEmpty(x) || f.omitZero && isZero(x) {
			continue
		}
		if err := c.member(out, f.name, x, s, at, depth); err != nil {
			return nil, err
		}
	}
	return out, c.required(out, s, at)
}

// isEmpty is the omitempty rule of encoding/json.
func isEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Struct:
		return false
	default:
		return v.IsZero()
	}
}

func isZero(v reflect.Value) bool {
	if z, ok := reflect.TypeAssert[interface{ IsZero() bool }](v); ok && (v.Kind() != reflect.Pointer || !v.IsNil()) {
		return z.IsZero()
	}
	return v.IsZero()
}
