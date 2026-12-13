package config

import (
	"crypto/subtle"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// redacted is what a set Secret prints instead of its value.
const redacted = "[REDACTED]"

// Secret is a configuration value that must not be printed: a password, a
// token, a key. Every way of printing it ([fmt] verbs, [log/slog],
// encoding/json, YAML, text marshaling) yields "[REDACTED]", or "" when it
// is empty; only [Secret.Value] returns the value.
//
// Load fills a Secret field from the environment (NAME=value, or
// NAME_FILE=<path> to read a file) or from a reference: "file:<path>" reads
// the file, "env:<NAME>" reads another variable. In the YAML file a Secret
// must be a reference; a literal there is refused with [ErrInlineSecret].
//
// The zero Secret is empty. Secret is an immutable value, safe for
// concurrent use, and comparable with ==; prefer [Secret.Equal] for
// comparisons against untrusted input.
type Secret struct {
	value string
}

// NewSecret returns a Secret holding value.
func NewSecret(value string) Secret { return Secret{value: value} }

// Value returns the secret value. Call it only where the value is used, never
// to log or display it.
func (s Secret) Value() string { return s.value }

// IsSet reports whether the secret is not empty.
func (s Secret) IsSet() bool { return s.value != "" }

// Equal reports whether the secret equals v, in time that depends on the
// lengths but not the contents.
func (s Secret) Equal(v string) bool {
	return subtle.ConstantTimeCompare([]byte(s.value), []byte(v)) == 1
}

// String returns "[REDACTED]", or "" when the secret is empty.
func (s Secret) String() string {
	if s.value == "" {
		return ""
	}
	return redacted
}

// GoString returns config.Secret("[REDACTED]") (or with "" when empty), for
// the %#v verb.
func (s Secret) GoString() string { return fmt.Sprintf("config.Secret(%q)", s.String()) }

// Format writes s.String() for every verb, so no verb (%v, %s, %q, %x, %d,
// ...) prints the value; %#v writes s.GoString().
func (s Secret) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = io.WriteString(f, s.GoString())
		return
	}
	_, _ = io.WriteString(f, s.String())
}

// LogValue returns s.String() as a string value, for [log/slog].
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText returns s.String(), so JSON and YAML encoders write
// "[REDACTED]" (or "") instead of the value.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// Secret reference prefixes.
const (
	refFile = "file:"
	refEnv  = "env:"
)

// isRef reports whether v is a secret reference.
func isRef(v string) bool {
	return strings.HasPrefix(v, refFile) || strings.HasPrefix(v, refEnv)
}

// resolveRef returns the value a reference points to. The error never holds
// the secret value.
func (l *loader) resolveRef(ref string) (string, error) {
	if target, ok := strings.CutPrefix(ref, refEnv); ok {
		if !validEnvName(target) {
			return "", newError(ErrInvalidValue, nil, "invalid secret reference: %s is not a valid variable name", quote(target))
		}
		v, ok := l.lookupAny(target)
		if !ok || v == "" {
			return "", newError(ErrSecretUnavailable, nil, "secret variable %s is not set", target)
		}
		return v, nil
	}
	target, _ := strings.CutPrefix(ref, refFile)
	if target == "" {
		return "", newError(ErrInvalidValue, nil, "invalid secret reference: file: needs a path")
	}
	data, err := l.read(target)
	if err != nil {
		return "", newError(ErrSecretUnavailable, err, "cannot read secret file: %v", err)
	}
	v := strings.TrimRight(string(data), "\r\n")
	if v == "" {
		return "", newError(ErrSecretUnavailable, nil, "secret file %s is empty", quote(target))
	}
	return v, nil
}

// validEnvName reports whether s is a portable environment variable name.
func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
