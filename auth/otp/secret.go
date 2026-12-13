package otp

import (
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidSecret is returned by [DecodeSecret] when its input is empty
// or not base32.
var ErrInvalidSecret = errors.New("otp: invalid secret")

// EncodeSecret returns secret in the form authenticator apps accept for
// manual entry and in [TOTP.URI]: RFC 4648 base32, upper case, without
// padding. For display, callers may split it into groups of four; for
// example "JBSW Y3DP EHPK 3PXP" (DecodeSecret accepts that form).
func EncodeSecret(secret []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
}

// DecodeSecret parses a base32 secret as people type or paste it: it
// ignores spaces, tabs, hyphens and trailing "=" padding, and accepts
// lower case. Any other character outside the base32 alphabet, including
// line breaks, is an error. It returns an error wrapping [ErrInvalidSecret]
// when nothing is left, the rest is not valid base32, or the last character
// carries nonzero bits beyond the final byte. The error never contains the
// input.
func DecodeSecret(s string) ([]byte, error) {
	var b strings.Builder

	b.Grow(len(s))

	for i := range len(s) {
		c := s[i]

		switch {
		case c == ' ' || c == '-' || c == '\t':
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - 'a' + 'A')
		case c >= 'A' && c <= 'Z', c >= '2' && c <= '7', c == '=':
			b.WriteByte(c)
		default:
			// The decoder would skip CR and LF; reject them and
			// everything else outside the alphabet here.
			return nil, fmt.Errorf("%w: not base32", ErrInvalidSecret)
		}
	}

	clean := strings.TrimRight(b.String(), "=")
	if clean == "" {
		return nil, fmt.Errorf("%w: empty", ErrInvalidSecret)
	}

	// A final group of 1, 3 or 6 characters cannot come from any input
	// length; the unpadded decoder would silently drop it.
	switch len(clean) % 8 {
	case 1, 3, 6:
		return nil, fmt.Errorf("%w: truncated", ErrInvalidSecret)
	}

	enc := base32.StdEncoding.WithPadding(base32.NoPadding)

	secret, err := enc.DecodeString(clean)
	if err != nil {
		return nil, fmt.Errorf("%w: not base32", ErrInvalidSecret)
	}

	// Nonzero bits after the last whole byte mean the text is not what
	// EncodeSecret produces; the decoder would drop them silently.
	if enc.EncodeToString(secret) != clean {
		return nil, fmt.Errorf("%w: trailing bits", ErrInvalidSecret)
	}

	return secret, nil
}
