package redact

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// Redacted is the placeholder written in place of every value this package
// hides.
const Redacted = "[REDACTED]"

// Secret holds a sensitive value of type T and hides it from every generic
// way of printing or encoding it: slog (LogValue), the fmt package with any
// verb, including %v, %+v, %#v, %s, %q and %x (Format, String, GoString),
// encoding/json (MarshalJSON) and text encoders (MarshalText). Each of them
// writes [Redacted]. The value comes out only through [Secret.Reveal], so
// the places that use it are easy to find.
//
// A Secret can be decoded from JSON (UnmarshalJSON decodes into the wrapped
// value), so configuration structs can hold secrets directly. Encoding it
// again writes [Redacted], not the value: a Secret does not survive a JSON
// round trip by design.
//
// The zero Secret holds the zero T. A Secret is not comparable (== does not
// compile; compare revealed values with crypto/subtle), and neither is any
// struct that holds one, directly or in a nested field, so == on such a
// struct does not compile either. The check happens at run time once the
// value is hidden behind an interface: comparing two such values through
// any, or using one as a map[any] key or in a map[any]T lookup, panics. Use
// pointers to the struct, or a separate comparable key, for those cases. A
// Secret is a plain value: copying it
// shares the wrapped value, which is never modified in place, and it is safe
// for concurrent use whenever T is.
type Secret[T any] struct {
	// p holds the value behind a pointer so that reflection-based printing
	// (an unexported Secret field under %+v, %#v or %p, or slog's text
	// handler) shows only an address. It is nil for the zero Secret.
	p *box[T]
	// _ makes Secret non-comparable: == and map keys are compile errors,
	// because comparing secrets with == would compare identity, not value,
	// and is not constant-time. Compare Reveal() results with
	// crypto/subtle instead.
	_ [0]func()
}

// box holds the wrapped value; it is never modified after creation.
type box[T any] struct{ v T }

// NewSecret wraps v in a Secret.
func NewSecret[T any](v T) Secret[T] {
	return Secret[T]{p: &box[T]{v: v}}
}

// Reveal returns the wrapped value. Call it only where the value is used,
// for example when building the request that needs it.
func (s Secret[T]) Reveal() T {
	if s.p == nil {
		var zero T
		return zero
	}
	return s.p.v
}

// LogValue implements [slog.LogValuer]: it logs [Redacted].
func (Secret[T]) LogValue() slog.Value {
	return slog.StringValue(Redacted)
}

// String implements [fmt.Stringer]: it returns [Redacted].
func (Secret[T]) String() string {
	return Redacted
}

// GoString implements [fmt.GoStringer]: it returns [Redacted].
func (Secret[T]) GoString() string {
	return Redacted
}

// Format implements [fmt.Formatter]: every verb, flag and width writes
// [Redacted] unchanged.
func (Secret[T]) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, Redacted)
}

// MarshalJSON implements [json.Marshaler]: it encodes the JSON string
// "[REDACTED]" and never fails.
func (Secret[T]) MarshalJSON() ([]byte, error) {
	return []byte(`"` + Redacted + `"`), nil
}

// MarshalText implements [encoding.TextMarshaler]: it returns [Redacted]
// and never fails.
func (Secret[T]) MarshalText() ([]byte, error) {
	return []byte(Redacted), nil
}

// UnmarshalJSON implements [json.Unmarshaler]: it decodes data into the
// wrapped value as encoding/json would decode it into a T. It returns the
// decoding error, which never contains the value.
func (s *Secret[T]) UnmarshalJSON(data []byte) error {
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("redact: decode secret: %w", stripValue(err))
	}
	s.p = &box[T]{v: v}
	return nil
}

// UnmarshalText implements [encoding.TextUnmarshaler], so environment and
// flag libraries can fill a Secret. It stores text as the wrapped value when
// T is string or []byte, or decodes it with T's own UnmarshalText when *T
// implements [encoding.TextUnmarshaler]. For any other T it returns an
// error that does not contain the text.
func (s *Secret[T]) UnmarshalText(text []byte) error {
	var v T
	switch p := any(&v).(type) {
	case *string:
		*p = string(text)
	case *[]byte:
		*p = bytes.Clone(text)
	case encoding.TextUnmarshaler:
		if err := p.UnmarshalText(text); err != nil {
			return fmt.Errorf("redact: decode secret: %w", stripValue(err))
		}
	default:
		return &decodeError{msg: "redact: secret type does not support text decoding"}
	}
	s.p = &box[T]{v: v}
	return nil
}

// stripValue keeps encoding/json errors from quoting the input. A syntax
// error only reports an offset, but a type error names the JSON value kind,
// number values, and other errors may echo text; replace those with a fixed message.
func stripValue(err error) error {
	if se, ok := errors.AsType[*json.SyntaxError](err); ok {
		return &decodeError{msg: fmt.Sprintf("invalid JSON at offset %d", se.Offset)}
	}
	if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return &decodeError{msg: "cannot decode JSON into " + te.Type.String()}
	}
	return &decodeError{msg: "invalid value"}
}

// decodeError is the error UnmarshalJSON wraps; it carries no part of the
// input.
type decodeError struct{ msg string }

func (e *decodeError) Error() string { return e.msg }
