package openairesponses

import (
	"fmt"
	"log/slog"
)

// redacted is what a [secret] prints as.
const redacted = "[REDACTED]"

// secret holds a credential. Every way fmt, log/slog and encoding/json
// print or encode it yields [redacted], so printing or logging a value that
// holds one (a Client, an error) cannot leak it. Use string(s) to read it.
type secret string

// String implements [fmt.Stringer].
func (secret) String() string { return redacted }

// GoString implements [fmt.GoStringer].
func (secret) GoString() string { return `"` + redacted + `"` }

// Format implements [fmt.Formatter] for every verb.
func (secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// LogValue implements [slog.LogValuer].
func (secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText implements [encoding.TextMarshaler].
func (secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Format implements [fmt.Formatter]. fmt cannot call methods on unexported
// struct fields, so a Client controls its own printing: every verb prints
// "openairesponses.Client{[REDACTED]}" and shows no field, so neither the
// key nor header values can leak.
func (c Client) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte("openairesponses.Client{" + redacted + "}"))
}

// String implements [fmt.Stringer] without exposing credentials.
func (c Client) String() string { return "openairesponses.Client{" + redacted + "}" }

// GoString implements [fmt.GoStringer] without exposing credentials.
func (c Client) GoString() string { return c.String() }

// LogValue implements [slog.LogValuer]: a Client logs as its name and base
// URL only.
func (c Client) LogValue() slog.Value {
	return slog.GroupValue(slog.String("name", c.name), slog.String("base_url", c.baseURL))
}

// Format implements [fmt.Formatter] and prints the wrapped error's text
// (already scrubbed of the key), never the struct's fields.
func (s scrubbed) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(s.Error())) }
