package ulid

import (
	"time"
)

// NewPrefixed returns a new ID in text form for a prefix known only at run
// time: prefix, "_" and a ULID from [New] in lowercase, for example
// "usr_01hf7yat0004hmasw9nf6yy093". The result is wire-compatible with
// [ID]: [ParseID] accepts it for any kind with the same prefix. Prefer
// the typed [ID] when the prefix is a compile-time constant.
//
// It returns an error wrapping [ErrInvalidPrefix] if prefix is empty, longer
// than [MaxPrefixLen], or not a lowercase letter followed by lowercase
// letters and digits. Use [Generator.NewPrefixed] when IDs created in the
// same millisecond must sort in creation order, or to inject a clock and
// entropy. It is safe for concurrent use.
func NewPrefixed(prefix string) (string, error) {
	return formatPrefixed(prefix, New())
}

// MustNewPrefixed is like [NewPrefixed] but panics if prefix is invalid.
// Use it for prefixes that are constants in code.
func MustNewPrefixed(prefix string) string {
	s, err := NewPrefixed(prefix)
	if err != nil {
		panic(err)
	}
	return s
}

// NewPrefixed returns a new ID in text form with the given prefix and a
// ULID for the generator's current time, as the package-level
// [NewPrefixed] does but strictly increasing within each millisecond. It
// returns an error wrapping [ErrInvalidPrefix] for an invalid prefix.
func (g *Generator) NewPrefixed(prefix string) (string, error) {
	return g.NewPrefixedAt(prefix, g.now())
}

// NewPrefixedAt is like [Generator.NewPrefixed] but with t as the time
// component. It returns an error wrapping [ErrInvalidPrefix] for an invalid
// prefix, and panics if t is out of range, as [Generator.NewAt] does.
func (g *Generator) NewPrefixedAt(prefix string, t time.Time) (string, error) {
	// Validate first so an invalid prefix does not consume generator state.
	if err := Prefix(prefix).Validate(); err != nil {
		return "", err
	}
	return formatPrefixed(prefix, g.NewAt(t))
}

func formatPrefixed(prefix string, u ULID) (string, error) {
	if err := Prefix(prefix).Validate(); err != nil {
		return "", err
	}
	b := make([]byte, 0, len(prefix)+1+EncodedLen)
	b = append(b, prefix...)
	b = append(b, Separator)
	return string(appendEncoded(b, &u, lowerAlphabet)), nil
}

// ValidPrefixed reports whether s is a well-formed ID of the form
// prefix + "_" + ULID with exactly the given prefix, as [ParseID] would
// accept for a kind with that prefix: the ULID part is 26 valid
// Crockford base32 characters in either case and is not the all-zero
// ULID. It is false for an invalid or empty prefix, and for a bare ULID.
// Use [SplitID] or [ParseID] when you need the error or the ULID.
func ValidPrefixed(prefix, s string) bool {
	if Prefix(prefix).Validate() != nil {
		return false
	}
	p, u, err := SplitID(s)
	return err == nil && string(p) == prefix && !u.IsZero()
}
