package redact

import (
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
// The zero Secret holds the zero T. A Secret is a plain value: copying it
// copies T, and it is safe for concurrent use whenever T is.
type Secret[T any] struct {
	v T
}

// NewSecret wraps v in a Secret.
func NewSecret[T any](v T) Secret[T] {
	return Secret[T]{v: v}
}

// Reveal returns the wrapped value. Call it only where the value is used,
// for example when building the request that needs it.
func (s Secret[T]) Reveal() T {
	return s.v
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
	s.v = v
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
