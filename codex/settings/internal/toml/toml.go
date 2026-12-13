// Package toml encodes Go values as TOML text for Codex "-c key=value"
// overrides: strings, booleans, numbers, arrays and inline tables, plus
// dotted keys. It is a one-way encoder with no dependencies.
package toml

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ErrUnsupported is wrapped by errors for values that TOML cannot hold.
var ErrUnsupported = errors.New("toml: unsupported value")

// String returns s as a TOML basic string. It fails on invalid UTF-8.
func String(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%w: invalid UTF-8 string", ErrUnsupported)
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

// Key returns one key segment: bare when it holds only letters, digits,
// "_" and "-", a quoted string otherwise.
func Key(seg string) (string, error) {
	if seg != "" && !strings.ContainsFunc(seg, func(r rune) bool {
		bare := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		return !bare
	}) {
		return seg, nil
	}
	return String(seg)
}

// DottedKey joins segments into a dotted key, quoting each as needed.
func DottedKey(segs ...string) (string, error) {
	if len(segs) == 0 {
		return "", fmt.Errorf("%w: empty key", ErrUnsupported)
	}
	parts := make([]string, len(segs))
	for i, s := range segs {
		k, err := Key(s)
		if err != nil {
			return "", err
		}
		parts[i] = k
	}
	return strings.Join(parts, "."), nil
}

// Value encodes v on one line. It accepts strings, booleans, integers,
// floats, slices and arrays of those, and maps with string keys (as inline
// tables, keys sorted). Anything else, and nil, wraps [ErrUnsupported].
func Value(v any) (string, error) {
	if v == nil {
		return "", fmt.Errorf("%w: nil", ErrUnsupported)
	}
	return value(reflect.ValueOf(v))
}

func value(rv reflect.Value) (string, error) {
	for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return "", fmt.Errorf("%w: nil", ErrUnsupported)
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.String:
		return String(rv.String())
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := rv.Uint()
		if u > math.MaxInt64 {
			return "", fmt.Errorf("%w: integer %d overflows int64", ErrUnsupported, u)
		}
		return strconv.FormatUint(u, 10), nil
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		switch {
		case math.IsNaN(f):
			return "nan", nil
		case math.IsInf(f, 1):
			return "inf", nil
		case math.IsInf(f, -1):
			return "-inf", nil
		}
		s := strconv.FormatFloat(f, 'g', -1, 64)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		return s, nil
	case reflect.Slice, reflect.Array:
		items := make([]string, rv.Len())
		for i := range items {
			s, err := value(rv.Index(i))
			if err != nil {
				return "", err
			}
			items[i] = s
		}
		return "[" + strings.Join(items, ", ") + "]", nil
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return "", fmt.Errorf("%w: map key type %s", ErrUnsupported, rv.Type().Key())
		}
		keys := rv.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		items := make([]string, len(keys))
		for i, k := range keys {
			ks, err := Key(k.String())
			if err != nil {
				return "", err
			}
			vs, err := value(rv.MapIndex(k))
			if err != nil {
				return "", err
			}
			items[i] = ks + " = " + vs
		}
		if len(items) == 0 {
			return "{}", nil
		}
		return "{ " + strings.Join(items, ", ") + " }", nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupported, rv.Type())
	}
}
