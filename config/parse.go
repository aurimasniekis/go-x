package config

import (
	"encoding"
	"errors"
	"reflect"
	"strconv"
	"strings"
)

// setString sets v (addressable) from its text form, the syntax of
// environment variables, flags and default tags:
//
//   - durations and byte sizes as [ParseDuration] and [ParseByteSize] read
//     them, other [encoding.TextUnmarshaler] types through UnmarshalText;
//   - booleans as [strconv.ParseBool], integers in base 10, floats;
//   - strings and byte slices as given (not trimmed);
//   - lists as comma-separated items (trimmed, empty items dropped);
//   - maps as comma-separated key=value pairs.
//
// The error wraps ErrInvalidValue.
func setString(v reflect.Value, raw string) error {
	t := v.Type()
	s := strings.TrimSpace(raw)
	switch {
	case isStdDuration(t):
		d, err := ParseDuration(raw)
		if err != nil {
			return err
		}
		v.SetInt(int64(d))
		return nil
	case t.Kind() == reflect.Pointer:
		p := reflect.New(t.Elem())
		if err := setString(p.Elem(), raw); err != nil {
			return err
		}
		v.Set(p)
		return nil
	case implementsText(t):
		u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr())
		if !ok {
			return invalidf("unsupported type %s", t)
		}
		if err := u.UnmarshalText([]byte(s)); err != nil {
			if errors.Is(err, ErrInvalidValue) {
				return newError(ErrInvalidValue, err, "%v", err)
			}
			return newError(ErrInvalidValue, err, "invalid %s %s: %v", typeName(t), quote(raw), err)
		}
		return nil
	case isBytes(t):
		v.SetBytes([]byte(raw))
		return nil
	}
	switch t.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return invalidf("invalid boolean %s: use true or false", quote(raw))
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, t.Bits())
		if err != nil {
			return numberError("integer", raw, err)
		}
		v.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(s, 10, t.Bits())
		if err != nil {
			return numberError("non-negative integer", raw, err)
		}
		v.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(s, t.Bits())
		if err != nil {
			return numberError("number", raw, err)
		}
		v.SetFloat(n)
	case reflect.Slice:
		parts := splitList(raw)
		list := reflect.MakeSlice(t, len(parts), len(parts))
		for i, part := range parts {
			if err := setString(list.Index(i), part); err != nil {
				return err
			}
		}
		v.Set(list)
	case reflect.Map:
		m := reflect.MakeMap(t)
		for _, part := range splitList(raw) {
			k, val, ok := strings.Cut(part, "=")
			if !ok {
				return invalidf("invalid map entry %s: use key=value", quote(part))
			}
			elem := reflect.New(t.Elem()).Elem()
			if err := setString(elem, strings.TrimSpace(val)); err != nil {
				return err
			}
			m.SetMapIndex(reflect.ValueOf(strings.TrimSpace(k)).Convert(t.Key()), elem)
		}
		v.Set(m)
	default:
		return invalidf("unsupported type %s", t)
	}
	return nil
}

func numberError(kind, raw string, err error) error {
	if errors.Is(err, strconv.ErrRange) {
		return invalidf("%s %s out of range", kind, quote(raw))
	}
	return invalidf("invalid %s %s", kind, quote(raw))
}

// splitList splits a comma-separated list, trimming items and dropping
// empty ones.
func splitList(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
