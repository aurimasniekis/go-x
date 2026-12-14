package openaistt

import (
	"fmt"
	"log/slog"
	"strings"
)

// redacted is what a [Client] prints in place of its key.
const redacted = "[REDACTED]"

// Format implements [fmt.Formatter]: every verb prints
// "openaistt.Client{[REDACTED]}" and no field, so the key cannot leak through
// fmt.
func (Client) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte("openaistt.Client{" + redacted + "}"))
}

// String implements [fmt.Stringer] without exposing the key.
func (Client) String() string { return "openaistt.Client{" + redacted + "}" }

// GoString implements [fmt.GoStringer] without exposing the key.
func (c Client) GoString() string { return c.String() }

// LogValue implements [slog.LogValuer]: a Client logs as its name and base
// URL only.
func (c Client) LogValue() slog.Value {
	if c.c == nil {
		return slog.GroupValue(slog.String("name", Name))
	}
	return slog.GroupValue(slog.String("name", c.c.name), slog.String("base_url", c.c.baseURL))
}

// scrub removes the API key from s.
func (c *config) scrub(s string) string {
	if c.key == "" {
		return s
	}
	return strings.ReplaceAll(s, c.key, redacted)
}

// scrubbed is an error whose text no longer contains the key; it still
// unwraps to the original for [errors.Is] and [errors.As].
type scrubbed struct {
	msg string
	err error
}

func (e *scrubbed) Error() string { return e.msg }
func (e *scrubbed) Unwrap() error { return e.err }

// scrubErr returns err with the API key removed from its text.
func (c *config) scrubErr(err error) error {
	if err == nil || c.key == "" {
		return err
	}
	if msg := err.Error(); strings.Contains(msg, c.key) {
		return &scrubbed{msg: c.scrub(msg), err: err}
	}
	return err
}
