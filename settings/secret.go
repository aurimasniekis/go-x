package settings

import (
	"bytes"
	"encoding/json"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/redact"
)

type secretOp uint8

const (
	keepSecret secretOp = iota
	replaceSecret
	clearSecret
)

// SecretChange says what a write does to one secret. The zero value keeps the
// stored value; [Replace] and [Clear] make the others. It holds its value in a
// redact.Secret, so printing or logging it shows nothing of it.
//
// In JSON, an absent field, null and "" keep, a non-empty string replaces and
// {"clear": true} removes. It is a plain value, safe to copy and to read from
// several goroutines.
type SecretChange struct {
	op    secretOp
	value redact.Secret[string]
}

// Replace returns a change that stores value as the secret. An empty value
// keeps the stored one, so a form submitted with an untouched secret field
// does not erase it.
//
// [Section.Put] refuses redact.Redacted as a value with [ErrInvalid]: it is
// what printing a redact.Secret gives, so a form filled that way and saved
// would otherwise overwrite the secret with the placeholder.
func Replace(value string) SecretChange {
	if value == "" {
		return SecretChange{}
	}
	return SecretChange{op: replaceSecret, value: redact.NewSecret(value)}
}

// Clear returns a change that removes the stored secret.
func Clear() SecretChange { return SecretChange{op: clearSecret} }

// MarshalJSON encodes a keep as null, a clear as {"clear":true} and a
// replacement as the string "[REDACTED]": the value never leaves this way, and
// [SecretChange.UnmarshalJSON] refuses the placeholder rather than store it.
func (c SecretChange) MarshalJSON() ([]byte, error) {
	switch c.op {
	case replaceSecret:
		return c.value.MarshalJSON()
	case clearSecret:
		return []byte(`{"clear":true}`), nil
	case keepSecret:
	}
	return []byte("null"), nil
}

// UnmarshalJSON decodes null or "" as keep, another string as [Replace] and
// {"clear": true} as [Clear]. Anything else, including the placeholder
// redact.Redacted that an encoded SecretChange or redact.Secret carries,
// returns an error wrapping [ErrInvalid] that does not quote the input.
func (c *SecretChange) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	switch {
	case string(data) == "null":
		*c = SecretChange{}
		return nil
	case len(data) > 0 && data[0] == '"':
		var s string
		if err := json.Unmarshal(data, &s); err == nil && s != redact.Redacted {
			*c = Replace(s)
			return nil
		}
	case len(data) > 0 && data[0] == '{':
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err == nil && len(m) == 1 && string(m["clear"]) == "true" {
			*c = Clear()
			return nil
		}
	}
	return apperr.Wrap(apperr.CodeInvalid, ErrInvalid, `a secret change is a string or {"clear": true}`)
}
