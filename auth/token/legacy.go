package token

import "slices"

// LegacyFormat describes tokens an application issued before it moved to
// this module, so that [Manager.Authenticate] keeps accepting them and
// they never have to be reissued. Pass it to [WithLegacyFormat]. The
// manager only verifies such tokens: [Manager.Issue] always makes tokens
// of its [Format].
//
// The application stores each old token's record in the manager's [Store]
// under the digest [LegacyFormat.Digest] computes; see the guide on
// keeping existing tokens.
//
// Implementations must be deterministic and safe for concurrent use. Both
// methods get the credential a client sent, so it is untrusted input and a
// secret: do not log it or put it in an error.
type LegacyFormat interface {
	// Check returns nil when raw has the shape of an old token, and an
	// error (by convention one wrapping [ErrMalformed]) when it does not.
	// It is called with anything a client sends, so it should reject by
	// length first and do no lookup, like [Format.Check].
	Check(raw string) error
	// Digest returns the digest under which the record of raw is stored:
	// the bytes, not a hex or base64 text of them. It is called only when
	// Check returned nil. An error means the digest cannot be computed
	// (for example a missing key), not that the token is bad:
	// Authenticate returns it wrapped instead of [ErrInvalid].
	Digest(raw string) ([]byte, error)
}

// WithLegacyFormat makes [Manager.Authenticate] also accept tokens of f.
// Give it once for each old format. A nil f is ignored. None is accepted
// by default.
//
// A token that has the shape of both the manager's [Format] and a legacy
// format is looked up under the [Hasher]'s digests first, then under the
// legacy ones. Remove the option once no stored old token is left; their
// records then stop authenticating.
func WithLegacyFormat(f LegacyFormat) Option {
	return func(c *config) {
		if f != nil {
			c.legacy = append(c.legacy, f)
		}
	}
}

// digests returns the digests to look raw up under, in order. known is
// false when raw is a token of no accepted format.
func (m *Manager[S]) digests(raw string) (out [][]byte, known bool, err error) {
	if m.format.Check(raw) == nil {
		known = true
		d, err := m.hasher.Digests(raw)
		if err != nil {
			return nil, known, err
		}
		out = slices.Clip(d) // never append into the hasher's array
	}
	for _, f := range m.legacy {
		if f.Check(raw) != nil {
			continue
		}
		d, err := f.Digest(raw)
		if err != nil {
			return nil, true, err
		}
		known = true
		out = append(out, d)
	}
	return out, known, nil
}
