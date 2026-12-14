package deepgram

import (
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

// redacted is what a [Client] prints in place of its key.
const redacted = "[REDACTED]"

// Format implements [fmt.Formatter]: every verb prints
// "deepgram.Client{[REDACTED]}" and no field, so the key cannot leak
// through fmt.
func (Client) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte("deepgram.Client{" + redacted + "}"))
}

// String implements [fmt.Stringer] without exposing the key.
func (Client) String() string { return "deepgram.Client{" + redacted + "}" }

// GoString implements [fmt.GoStringer] without exposing the key.
func (c Client) GoString() string { return c.String() }

// LogValue implements [slog.LogValuer]: a Client logs as its name and base
// URL only.
func (c Client) LogValue() slog.Value {
	if c.c == nil {
		return slog.GroupValue(slog.String("name", Name))
	}
	base := c.c.baseURL
	if u, err := url.Parse(base); err == nil {
		u.User = nil // no userinfo, in case a proxy URL carries it
		base = u.String()
	}
	return slog.GroupValue(slog.String("name", Name), slog.String("base_url", base))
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
	if err == nil {
		return nil
	}
	if msg := err.Error(); strings.Contains(msg, c.key) {
		return &scrubbed{msg: c.scrub(msg), err: err}
	}
	return err
}
