package token

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"io"
	"regexp"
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
	// PublicIDLen is the length of the public identifier in a token of a
	// format made with [NewPublicIDFormat]: 40 random bits as lowercase
	// base32 (a-z, 2-7).
	PublicIDLen = 8

	// publicIDBytes is the number of random bytes PublicIDLen encodes.
	publicIDBytes = 5
	// redacted replaces a secret, as the redact module writes it.
	redacted = "[REDACTED]"
)

// Format is the wire format of one kind of token:
// "<app>_<kind>_" followed by 43 characters of unpadded base64url that
// carry 32 random bytes, for example
// "acme_at_q3Jf0xg1lT9z8mV4nR2bKcWuY7pXeHsA5dGiLoNtB6E".
//
// [NewPublicIDFormat] makes the other shape, which also carries a public
// identifier: "<app>_<kind>_<id>_<secret>" or "<app>_<id>_<secret>".
//
// The fixed prefix lets secret scanners recognize leaked tokens and lets
// a server route a token to the right store by its kind before any
// lookup. There is no checksum, and a token is only ever authenticated by
// its digest (see [Hasher]), public identifier or not.
//
// Create a Format with [NewFormat], [NewPublicIDFormat] or their Must
// variants. The zero Format is
// invalid: [Format.New] and [Format.Check] return [ErrInvalidFormat].
// A Format is a small immutable value, safe for concurrent use.
type Format struct {
	prefix   string
	publicID bool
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

// NewPublicIDFormat returns a Format whose tokens carry a random public
// identifier of [PublicIDLen] characters before the secret:
// "<app>_<kind>_<id>_<secret>", or "<app>_<id>_<secret>" when kind is "".
// The identifier is not a secret. The manager stores it in
// [Record.PublicID], [Manager.FindByPublicID] looks a token up by it and
// [Format.Redact] keeps it, so people and logs can name a token without
// holding it. A [Manager] with such a format needs a [PublicIDStore].
//
// app and kind follow the rules of [NewFormat], except that kind may be
// empty. It returns an error wrapping [ErrInvalidFormat] otherwise.
func NewPublicIDFormat(app, kind string) (Format, error) {
	if err := checkPart(app); err != nil {
		return Format{}, fmt.Errorf("%w: app %q: %w", ErrInvalidFormat, app, err)
	}
	prefix := app + "_"
	if kind != "" {
		if err := checkPart(kind); err != nil {
			return Format{}, fmt.Errorf("%w: kind %q: %w", ErrInvalidFormat, kind, err)
		}
		prefix += kind + "_"
	}
	return Format{prefix: prefix, publicID: true}, nil
}

// MustPublicIDFormat is like [NewPublicIDFormat] but panics on an invalid
// app or kind. Use it for package-level constants.
func MustPublicIDFormat(app, kind string) Format {
	f, err := NewPublicIDFormat(app, kind)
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
func (f Format) Len() int { return f.secretStart() + EncodedSecretLen }

// secretStart returns where the secret begins in a token.
func (f Format) secretStart() int {
	if f.publicID {
		return len(f.prefix) + PublicIDLen + 1
	}
	return len(f.prefix)
}

// String returns the prefix followed by "...", for logs and errors.
func (f Format) String() string { return f.prefix + "..." }

// New returns a fresh raw token: the prefix and [SecretLen] bytes read
// from r, encoded as base64url, with a random public identifier and "_"
// between them for a format from [NewPublicIDFormat]. A nil r reads from [crypto/rand.Reader];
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
	var b [publicIDBytes + SecretLen]byte
	n := SecretLen
	if f.publicID {
		n += publicIDBytes
	}
	if _, err := io.ReadFull(r, b[:n]); err != nil {
		return "", fmt.Errorf("token: read random bytes: %w", err)
	}
	head := f.prefix
	if f.publicID {
		head += strings.ToLower(base32.StdEncoding.EncodeToString(b[:publicIDBytes])) + "_"
	}
	return head + base64.RawURLEncoding.EncodeToString(b[n-SecretLen:n]), nil
}

// Check reports whether raw has the shape of a token of this format: the
// prefix, then the public identifier and "_" if the format has one, then
// exactly [EncodedSecretLen] characters of canonical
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
	start := f.secretStart()
	if f.publicID {
		for i := len(f.prefix); i < start-1; i++ {
			if !isBase32Lower(raw[i]) {
				return fmt.Errorf("%w: character %d is not lowercase base32", ErrMalformed, i)
			}
		}
		if raw[start-1] != '_' {
			return fmt.Errorf("%w: want %q after the public identifier", ErrMalformed, "_")
		}
	}
	body := raw[start:]
	for i := range len(body) {
		if !isBase64URL(body[i]) {
			return fmt.Errorf("%w: character %d is not base64url", ErrMalformed, start+i)
		}
	}
	// 43 characters carry 258 bits; the last 2 must be zero in the
	// canonical encoding of 32 bytes.
	if base64URLValue(body[EncodedSecretLen-1])&0x3 != 0 {
		return fmt.Errorf("%w: non-canonical encoding", ErrMalformed)
	}
	return nil
}

// Pattern returns a regular expression that finds tokens of this format
// inside other text. Its group named "secret" covers only the secret part,
// so a masker that replaces that group keeps the prefix and the public
// identifier; the redact module's WithPatterns does exactly that. It
// matches a secret of any length, so that a truncated token is found too.
// It returns nil for the zero Format.
func (f Format) Pattern() *regexp.Regexp {
	if f.prefix == "" {
		return nil
	}
	head := regexp.QuoteMeta(f.prefix)
	if f.publicID {
		// Looser than Check, so that a mistyped identifier does not leave
		// the secret unmasked.
		head += fmt.Sprintf("[A-Za-z0-9]{%d}_", PublicIDLen)
	}
	return regexp.MustCompile("(?P<head>" + head + ")(?P<secret>[A-Za-z0-9_-]+)")
}

// Redact returns s with the secret of every token of this format replaced
// by "[REDACTED]", keeping the prefix and the public identifier, such as
// "acme_at_k3j7qz2a_[REDACTED]". The rest of s is unchanged. It only knows
// this format: use it (or [Format.Pattern]) for each format a program
// accepts. The zero Format returns s as it is.
func (f Format) Redact(s string) string {
	if f.prefix == "" || !strings.Contains(s, f.prefix) {
		return s
	}
	return f.Pattern().ReplaceAllString(s, "${head}"+redacted)
}

// Hint returns the last [HintLen] characters of raw, which records keep
// so that a person can tell their tokens apart ("acme_at_...Xy4Q"). The
// hint is 22 bits of a 256-bit secret, which is safe to show. It returns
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

// isBase32Lower reports whether c is in the lowercase base32 alphabet.
func isBase32Lower(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '2' && c <= '7'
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
