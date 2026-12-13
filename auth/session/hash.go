package session

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"log/slog"
	"slices"
)

// MinKeyLen is the shortest secret an [HMACKey] may have: 32 bytes.
const MinKeyLen = 32

// Hasher turns a session token into the lookup digests a [Store]
// indexes. Only digests are stored, never tokens, so a leaked session
// table cannot be used to sign in.
//
// Tokens carry 256 random bits, so a fast hash is enough: there is
// nothing to brute-force. A keyed hash ([NewHMAC]) also makes a leaked
// digest table useless for confirming a stolen token without the key.
//
// Implementations must be deterministic and safe for concurrent use.
type Hasher interface {
	// Digest returns the digest to store for a new token.
	Digest(token string) ([]byte, error)
	// Digests returns every digest token may be stored under, the
	// current one first. A keyed hasher returns one per key, so sessions
	// created before a key rotation keep working.
	Digests(token string) ([][]byte, error)
}

// SHA256Hasher digests tokens with SHA-256 over a domain and the token.
// Its digests are 32 bytes. Create it with [NewSHA256]; the zero value
// uses the empty domain. It is safe for concurrent use.
type SHA256Hasher struct {
	domain string
}

// NewSHA256 returns an unkeyed SHA-256 [Hasher]. domain separates the
// digests of different applications or token kinds that share a store;
// the [Manager]'s default is the namespace followed by "/session/v1".
func NewSHA256(domain string) SHA256Hasher { return SHA256Hasher{domain: domain} }

// Digest returns SHA-256 of the length-prefixed domain and the token. It
// never fails.
func (h SHA256Hasher) Digest(token string) ([]byte, error) {
	return digestSum(sha256.New(), h.domain, token), nil
}

// Digests returns the single digest of token. It never fails.
func (h SHA256Hasher) Digests(token string) ([][]byte, error) {
	d, _ := h.Digest(token)
	return [][]byte{d}, nil
}

// HMACKey is one key of an [HMACHasher].
type HMACKey struct {
	// Version identifies the key, 1 to 255. It is the first byte of every
	// digest made with the key, so a store can tell which sessions still
	// rely on an old key.
	Version uint8
	// Secret is the key material, at least [MinKeyLen] random bytes. Load
	// it from a secret store, never from source code.
	Secret []byte
}

// Format implements [fmt.Formatter]: the secret is never printed.
func (k HMACKey) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "session.HMACKey{Version:%d Secret:[REDACTED]}", k.Version)
}

// LogValue implements [slog.LogValuer]: the secret is never logged.
func (k HMACKey) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("version", int(k.Version)), slog.String("secret", "[REDACTED]"))
}

// HMACHasher digests tokens with HMAC-SHA-256 under versioned keys. Its
// digests are 33 bytes: the key version, then the MAC of the
// length-prefixed domain and the token. Create it with [NewHMAC]; it is
// immutable and safe for concurrent use. The zero value has no keys and
// fails every call with [ErrInvalidKey].
type HMACHasher struct {
	domain string
	keys   []HMACKey
}

// Format implements [fmt.Formatter]: key material is never printed.
func (h HMACHasher) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprint(f, "session.HMACHasher{keys:[REDACTED]}")
}

// LogValue implements [slog.LogValuer]: key material is never logged.
func (h HMACHasher) LogValue() slog.Value { return slog.StringValue("[REDACTED]") }

// NewHMAC returns a keyed [Hasher]. The first key is current: new
// sessions are digested with it. Later keys only find sessions created
// before a rotation; drop them once those sessions have expired (at
// most the absolute lifetime after the rotation).
//
// It returns an error wrapping [ErrInvalidKey] when no key is given, a
// key is shorter than [MinKeyLen], has version 0, or two keys share a
// version. The error never contains key material. Secrets are copied.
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

// Digest returns the digest of token under the current key. It returns
// [ErrInvalidKey] only for a zero HMACHasher.
func (h *HMACHasher) Digest(token string) ([]byte, error) {
	if len(h.keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKey)
	}
	return h.digest(h.keys[0], token), nil
}

// Digests returns the digest of token under every key, the current key
// first. It returns [ErrInvalidKey] only for a zero HMACHasher.
func (h *HMACHasher) Digests(token string) ([][]byte, error) {
	if len(h.keys) == 0 {
		return nil, fmt.Errorf("%w: no keys", ErrInvalidKey)
	}
	out := make([][]byte, len(h.keys))
	for i, k := range h.keys {
		out[i] = h.digest(k, token)
	}
	return out, nil
}

// digest computes version || HMAC(secret, domain, token).
func (h *HMACHasher) digest(k HMACKey, token string) []byte {
	return append([]byte{k.Version}, digestSum(hmac.New(sha256.New, k.Secret), h.domain, token)...)
}

// digestSum writes len(domain), domain and msg to hh and returns its sum.
func digestSum(hh hash.Hash, domain, msg string) []byte {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(domain)))
	hh.Write(n[:])
	hh.Write([]byte(domain))
	hh.Write([]byte(msg))
	return hh.Sum(nil)
}
