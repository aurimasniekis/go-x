package keyring

import "encoding/binary"

// AAD encodes parts as additional data for [Keyring.Seal]: each part is
// preceded by its length, so different splits never encode the same
// (AAD("ab", "c") differs from AAD("a", "bc")). Bind a sealed value to its
// location, for example AAD("users", "totp_secret", userID), so that it
// cannot be copied to another row or column.
func AAD(parts ...string) []byte {
	n := 0
	for _, p := range parts {
		n += binary.MaxVarintLen64 + len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range parts {
		out = binary.AppendUvarint(out, uint64(len(p)))
		out = append(out, p...)
	}
	return out
}

// Sealer seals and opens values for one purpose of a [Keyring]. It has
// the method set of the Sealer interfaces that storage-backed modules
// (such as session and OIDC managers) define, so a keyring plugs into
// them without those modules importing this one. Create it with
// [Keyring.Sealer]; it is a small value, safe for concurrent use. The zero
// Sealer fails with [ErrUnknownPurpose].
type Sealer struct {
	kr *Keyring
	p  Purpose
}

// Sealer returns a [Sealer] for purpose p. It does not check p: an
// unknown purpose fails on use with [ErrUnknownPurpose].
func (kr *Keyring) Sealer(p Purpose) Sealer { return Sealer{kr: kr, p: p} }

// Seal calls [Keyring.Seal] with the Sealer's purpose.
func (s Sealer) Seal(aad, plaintext []byte) ([]byte, error) { return s.kr.Seal(s.p, aad, plaintext) }

// Open calls [Keyring.Open] with the Sealer's purpose.
func (s Sealer) Open(aad, sealed []byte) ([]byte, error) { return s.kr.Open(s.p, aad, sealed) }

// NeedsReseal calls [Keyring.NeedsReseal] with the Sealer's purpose.
func (s Sealer) NeedsReseal(sealed []byte) bool { return s.kr.NeedsReseal(s.p, sealed) }

// Reseal calls [Keyring.Reseal] with the Sealer's purpose.
func (s Sealer) Reseal(aad, sealed []byte) ([]byte, error) { return s.kr.Reseal(s.p, aad, sealed) }

// Hasher turns secrets such as bearer tokens into lookup digests with the
// keys of one purpose of a [Keyring]. It has the method set of the
// auth/token module's Hasher interface: Digest for a newly issued token,
// Digests for lookups across key versions. Digests are tags from
// [Keyring.MAC], [TagSize] bytes. Create it with [Keyring.Hasher]; it is a
// small value, safe for concurrent use. The zero Hasher fails with
// [ErrUnknownPurpose].
type Hasher struct {
	kr *Keyring
	p  Purpose
}

// Hasher returns a [Hasher] for purpose p. Use a purpose of its own for
// each kind of digest. It does not check p: an unknown purpose fails on
// use with [ErrUnknownPurpose].
func (kr *Keyring) Hasher(p Purpose) Hasher { return Hasher{kr: kr, p: p} }

// Digest returns the tag of raw under the active key ([Keyring.MAC]).
func (h Hasher) Digest(raw string) ([]byte, error) { return h.kr.MAC(h.p, []byte(raw)) }

// Digests returns the tags of raw under every loaded key, the active key
// first ([Keyring.MACAll]).
func (h Hasher) Digests(raw string) ([][]byte, error) { return h.kr.MACAll(h.p, []byte(raw)) }
