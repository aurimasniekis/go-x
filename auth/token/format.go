package token

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
)

const (
	// SecretLen is the number of random bytes in a token: 256 bits.
	SecretLen = 32
	// EncodedSecretLen is the length of the random part of a token: 32
	// bytes in unpadded base64url.
	EncodedSecretLen = 43
	// HintLen is the number of trailing characters [Hint] keeps.
	HintLen = 4
	// MaxPartLen is the longest app or kind part of a [Format].
	MaxPartLen = 32
)

// Format is the wire format of one kind of token:
// "<app>_<kind>_" followed by 43 characters of unpadded base64url that
// carry 32 random bytes, for example
// "acme_at_q3Jf0xg1lT9z8mV4nR2bKcWuY7pXeHsA5dGiLoNtB6E".
//
// The fixed prefix lets secret scanners recognize leaked tokens and lets
// a server route a token to the right store by its kind before any
// lookup. There is no public ID part and no checksum: the token is only
// ever looked up by its digest (see [Hasher]).
//
// Create a Format with [NewFormat] or [MustFormat]. The zero Format is
// invalid: [Format.New] and [Format.Check] return [ErrInvalidFormat].
// A Format is a small immutable value, safe for concurrent use.
type Format struct {
	prefix string
}

// NewFormat returns the Format "<app>_<kind>_". app and kind are each 1
// to [MaxPartLen] lowercase ASCII letters and digits, starting with a
// letter, such as "acme" and "at" (API token) or "pat". It returns an
// error wrapping [ErrInvalidFormat] otherwise.
//
// Prefixes are part of a system's public contract: once tokens with a
// prefix are issued, changing it invalidates them.
func NewFormat(app, kind string) (Format, error) {
	if err := checkPart(app); err != nil {
		return Format{}, fmt.Errorf("%w: app %q: %w", ErrInvalidFormat, app, err)
	}
	if err := checkPart(kind); err != nil {
		return Format{}, fmt.Errorf("%w: kind %q: %w", ErrInvalidFormat, kind, err)
	}
	return Format{prefix: app + "_" + kind + "_"}, nil
}

// MustFormat is like [NewFormat] but panics on an invalid app or kind.
// Use it for package-level constants.
func MustFormat(app, kind string) Format {
	f, err := NewFormat(app, kind)
	if err != nil {
		panic(err)
	}
	return f
}

// checkPart validates one part of a prefix.
func checkPart(s string) error {
	if s == "" || len(s) > MaxPartLen {
		return fmt.Errorf("%w: length %d, want 1 to %d", errPart, len(s), MaxPartLen)
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		case i == 0:
			return fmt.Errorf("%w: must start with a lowercase letter", errPart)
		default:
			return fmt.Errorf("%w: character %d is not a lowercase letter or digit", errPart, i)
		}
	}
	return nil
}

// Prefix returns the fixed start of every token of this format, such as
// "acme_at_". It is "" for the zero Format.
func (f Format) Prefix() string { return f.prefix }

// Len returns the length of a token of this format.
func (f Format) Len() int { return len(f.prefix) + EncodedSecretLen }

// String returns the prefix followed by "...", for logs and errors.
func (f Format) String() string { return f.prefix + "..." }

// New returns a fresh raw token: the prefix and [SecretLen] bytes read
// from r, encoded as base64url. A nil r reads from [crypto/rand.Reader];
// inject a fixed reader only in tests. It returns an error wrapping
// [ErrInvalidFormat] for the zero Format, or the read error from r.
//
// The raw token is a secret: show it to its owner once and store only
// its digest.
func (f Format) New(r io.Reader) (string, error) {
	if f.prefix == "" {
		return "", ErrInvalidFormat
	}
	if r == nil {
		r = rand.Reader
	}
	var b [SecretLen]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", fmt.Errorf("token: read random bytes: %w", err)
	}
	return f.prefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Check reports whether raw has the shape of a token of this format: the
// prefix, then exactly [EncodedSecretLen] characters of canonical
// unpadded base64url. It does no lookup, so call it first to reject
// garbage cheaply. It returns an error wrapping [ErrMalformed] (or
// [ErrInvalidFormat] for the zero Format); the error never contains raw.
func (f Format) Check(raw string) error {
	if f.prefix == "" {
		return ErrInvalidFormat
	}
	if len(raw) != f.Len() {
		return fmt.Errorf("%w: length %d, want %d", ErrMalformed, len(raw), f.Len())
	}
	if !strings.HasPrefix(raw, f.prefix) {
		return fmt.Errorf("%w: want prefix %q", ErrMalformed, f.prefix)
	}
	body := raw[len(f.prefix):]
	for i := range len(body) {
		if !isBase64URL(body[i]) {
			return fmt.Errorf("%w: character %d is not base64url", ErrMalformed, len(f.prefix)+i)
		}
	}
	// 43 characters carry 258 bits; the last 2 must be zero in the
	// canonical encoding of 32 bytes.
	if base64URLValue(body[EncodedSecretLen-1])&0x3 != 0 {
		return fmt.Errorf("%w: non-canonical encoding", ErrMalformed)
	}
	return nil
}

// Hint returns the last [HintLen] characters of raw, which records keep
// so that a person can tell their tokens apart ("acme_at_...Xy4Q"). The
// hint is 24 bits of a 256-bit secret, which is safe to show. It returns
// "" when raw is shorter than HintLen.
func Hint(raw string) string {
	if len(raw) < HintLen {
		return ""
	}
	return raw[len(raw)-HintLen:]
}

// isBase64URL reports whether c is in the base64url alphabet.
func isBase64URL(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// base64URLValue returns the 6-bit value of a base64url character.
func base64URLValue(c byte) byte {
	switch {
	case c >= 'A' && c <= 'Z':
		return c - 'A'
	case c >= 'a' && c <= 'z':
		return c - 'a' + 26
	case c >= '0' && c <= '9':
		return c - '0' + 52
	case c == '-':
		return 62
	default:
		return 63
	}
}
