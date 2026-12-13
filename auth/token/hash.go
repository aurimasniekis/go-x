package token

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"slices"
)

// MinKeyLen is the shortest secret an [HMACKey] may have: 32 bytes.
const MinKeyLen = 32

// Hasher turns a raw token into the lookup digests a [Store] indexes.
// Only digests are stored, never raw tokens, so a leaked database does
// not leak usable tokens.
//
// Tokens carry 256 random bits, so a fast hash is enough: there is
// nothing to brute-force. A keyed hash ([NewHMAC]) additionally makes a
// leaked digest table useless without the key.
//
// Implementations must be deterministic and safe for concurrent use.
type Hasher interface {
	// Digest returns the digest to store for a newly issued token.
	Digest(raw string) ([]byte, error)
	// Digests returns every digest raw may be stored under, the current
	// one first. A keyed hasher returns one per key, which lets old
	// tokens keep working while keys rotate.
	Digests(raw string) ([][]byte, error)
}

// SHA256Hasher digests tokens with SHA-256 over a domain and the raw
// token. Its digests are 32 bytes. Create it with [NewSHA256]; the zero
// value uses the empty domain. It is safe for concurrent use.
type SHA256Hasher struct {
	domain string
}

// NewSHA256 returns an unkeyed SHA-256 [Hasher]. domain separates the
// digests of different token kinds or applications that share a store;
// the [Manager]'s default uses the format's prefix.
func NewSHA256(domain string) SHA256Hasher { return SHA256Hasher{domain: domain} }

// Digest returns SHA-256 of the domain (length-prefixed) and raw. It
// never fails.
func (h SHA256Hasher) Digest(raw string) ([]byte, error) {
	return sum(sha256.New(), h.domain, raw), nil
}

// Digests returns the single digest of raw. It never fails.
func (h SHA256Hasher) Digests(raw string) ([][]byte, error) {
	d, _ := h.Digest(raw)
	return [][]byte{d}, nil
}

// HMACKey is one key of an [HMACHasher].
type HMACKey struct {
	// Version identifies the key, 1 to 255. It is the first byte of every
	// digest made with the key, so a store can count the tokens still
	// relying on an old key before it is retired.
	Version uint8
	// Secret is the key material, at least [MinKeyLen] random bytes. Load
	// it from a secret store, never from source code.
	Secret []byte
}

// HMACHasher digests tokens with HMAC-SHA-256 under versioned keys.
// Its digests are 33 bytes: the key version, then the MAC of the domain
// (length-prefixed) and the raw token. Create it with [NewHMAC]; it is
// immutable and safe for concurrent use. The zero value has no keys and
// fails every call with [ErrInvalidKey].
type HMACHasher struct {
	domain string
	keys   []HMACKey
}

// String returns a placeholder; it never shows key material, so printing
// the hasher with fmt or slog is safe.
func (h *HMACHasher) String() string {
	if h == nil {
		return "token.HMACHasher(nil)"
	}
	return fmt.Sprintf("token.HMACHasher{domain: %q, keys: %d, secrets redacted}", h.domain, len(h.keys))
}

// GoString is like [HMACHasher.String], for the %#v verb.
func (h *HMACHasher) GoString() string { return h.String() }

// String returns the key version with the secret redacted.
func (k HMACKey) String() string {
	return fmt.Sprintf("token.HMACKey{Version: %d, Secret: redacted}", k.Version)
}

// GoString is like [HMACKey.String], for the %#v verb.
func (k HMACKey) GoString() string { return k.String() }

// NewHMAC returns a keyed [Hasher]. The first key is current: new tokens
// are digested with it. Later keys are only used to find tokens issued
// before a rotation; drop them once no stored digest starts with their
// version (or those tokens have expired). See the key rotation guide.
//
// It returns an error wrapping [ErrInvalidKey] when no key is given, a
// key is shorter than [MinKeyLen], has version 0, or two keys share a
// version. The error never contains key material. The secrets are copied.
func NewHMAC(domain string, keys ...HMACKey) (*HMACHasher, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKey)
	}
	h := &HMACHasher{domain: domain, keys: make([]HMACKey, 0, len(keys))}
	for i, k := range keys {
		switch {
		case k.Version == 0:
			return nil, fmt.Errorf("%w: key %d: version 0", ErrInvalidKey, i)
		case len(k.Secret) < MinKeyLen:
			return nil, fmt.Errorf("%w: key version %d: %d bytes, want at least %d", ErrInvalidKey, k.Version, len(k.Secret), MinKeyLen)
		case slices.ContainsFunc(h.keys, func(o HMACKey) bool { return o.Version == k.Version }):
			return nil, fmt.Errorf("%w: version %d repeated", ErrInvalidKey, k.Version)
		}
		h.keys = append(h.keys, HMACKey{Version: k.Version, Secret: slices.Clone(k.Secret)})
	}
	return h, nil
}

// Digest returns the digest of raw under the current key. It returns
// [ErrInvalidKey] only for a zero HMACHasher, which has no keys.
func (h *HMACHasher) Digest(raw string) ([]byte, error) {
	if len(h.keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKey)
	}
	return h.digest(h.keys[0], raw), nil
}

// Digests returns the digest of raw under every key, the current key
// first. It returns [ErrInvalidKey] only for a zero HMACHasher.
func (h *HMACHasher) Digests(raw string) ([][]byte, error) {
	if len(h.keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKey)
	}
	out := make([][]byte, len(h.keys))
	for i, k := range h.keys {
		out[i] = h.digest(k, raw)
	}
	return out, nil
}

// digest computes version || HMAC(secret, domain, raw).
func (h *HMACHasher) digest(k HMACKey, raw string) []byte {
	return append([]byte{k.Version}, sum(hmac.New(sha256.New, k.Secret), h.domain, raw)...)
}

// sum writes len(domain), domain and raw to hh and returns its sum.
func sum(hh hash.Hash, domain, raw string) []byte {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(domain)))
	hh.Write(n[:])
	hh.Write([]byte(domain))
	hh.Write([]byte(raw))
	return hh.Sum(nil)
}
