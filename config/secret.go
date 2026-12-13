package config

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// concurrent use. It is not comparable: == and map keys do not compile
// (through an interface they panic); compare with [Secret.Equal].
type Secret struct {
	// p holds the value behind a pointer so that reflection-based printing
	// (an unexported Secret field under %+v, %#v or %p, or slog's text
	// handler) shows only an address. It is nil for the zero Secret.
	p *string
	// _ makes Secret non-comparable, so == would not compare identity or
	// leak timing.
	_ [0]func()
}

// NewSecret returns a Secret holding value. An empty value gives the zero
// Secret.
func NewSecret(value string) Secret {
	if value == "" {
		return Secret{}
	}
	return Secret{p: &value}
}

// value returns the held string.
func (s Secret) value() string {
	if s.p == nil {
		return ""
	}
	return *s.p
}

// Value returns the secret value. Call it only where the value is used, never
// to log or display it.
func (s Secret) Value() string { return s.value() }

// IsSet reports whether the secret is not empty.
func (s Secret) IsSet() bool { return s.p != nil }

// Equal reports whether the secret equals v, in time that depends on the
// lengths but not the contents.
func (s Secret) Equal(v string) bool {
	return subtle.ConstantTimeCompare([]byte(s.value()), []byte(v)) == 1
}

// String returns "[REDACTED]", or "" when the secret is empty.
func (s Secret) String() string {
	if s.p == nil {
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
			return "", newError(ErrInvalidValue, nil, "invalid secret reference: the env: reference is not a valid variable name")
		}
		v, ok := l.lookupAny(target)
		if !ok || v == "" {
			return "", newError(ErrSecretUnavailable, nil, "the secret variable named by the reference is not set")
		}
		return v, nil
	}
	target, _ := strings.CutPrefix(ref, refFile)
	if target == "" {
		return "", newError(ErrInvalidValue, nil, "invalid secret reference: file: needs a path")
	}
	// The reference may be a mistyped secret, so no error names the path.
	data, err := l.read(target, true)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			return "", newError(ErrTooLarge, nil, "secret file is larger than %d bytes", l.max)
		}
		// Only the cause of an *fs.PathError is known not to name the path; any
		// other error (a custom ReadFile) is left out.
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			return "", newError(ErrSecretUnavailable, pe.Err, "cannot read secret file: %v", pe.Err)
		}
		return "", newError(ErrSecretUnavailable, nil, "cannot read secret file")
	}
	v := strings.TrimRight(string(data), "\r\n")
	if v == "" {
		return "", newError(ErrSecretUnavailable, nil, "secret file is empty")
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
