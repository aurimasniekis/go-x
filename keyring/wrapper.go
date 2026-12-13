package keyring

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// KEKSize is the length of a key-encryption key in bytes (AES-256).
const KEKSize = 32

// KeyWrapper encrypts and decrypts data keys under a key-encryption key
// (KEK) that lives outside the key store: in memory ([LocalWrapper]), or
// in a KMS or a secrets manager's transit engine. A wrapped key is only
// as safe as the KEK.
//
// Implementations must be safe for concurrent use, must authenticate aad
// (Unwrap with other aad fails), and should return an error wrapping
// [ErrDecrypt] when Unwrap fails authentication, so that the keyring can
// tell a wrong KEK ([ErrWrongWrapper]) from an unreachable service.
type KeyWrapper interface {
	// ID identifies the KEK. It is stored next to every wrapped key, so it
	// must not reveal the KEK, and must stay the same for the same KEK.
	ID() string
	// Wrap encrypts key, binding aad.
	Wrap(ctx context.Context, key, aad []byte) ([]byte, error)
	// Unwrap decrypts a wrapped key, checking aad.
	Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error)
}

// localFormat is the first byte of every value wrapped by a LocalWrapper.
const localFormat = 0x01

// LocalWrapper is a [KeyWrapper] that holds a 32-byte KEK in memory and
// wraps with AES-256-GCM under a random 96-bit nonce. A wrapped key is
// 1 format byte, the nonce, the ciphertext and the 16-byte tag (61 bytes
// for a data key). Create it with [NewLocalWrapper]; it is immutable and
// safe for concurrent use. The zero value is not usable.
type LocalWrapper struct {
	id   string
	aead cipher.AEAD
}

// NewLocalWrapper returns a [LocalWrapper] for kek, which it does not
// retain. It returns an error wrapping [ErrInvalidKEK] when kek is not
// [KEKSize] bytes or is all zero. Load kek from a file or a secret store
// readable only by the service, never from source code; see [ParseKEK].
func NewLocalWrapper(kek []byte) (*LocalWrapper, error) {
	if len(kek) != KEKSize {
		return nil, fmt.Errorf("%w: %d bytes, want %d", ErrInvalidKEK, len(kek), KEKSize)
	}
	if bytes.Equal(kek, make([]byte, KEKSize)) {
		return nil, fmt.Errorf("%w: all zero", ErrInvalidKEK)
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKEK, err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKEK, err)
	}
	mac := hmac.New(sha256.New, kek)
	mac.Write([]byte("go-x/keyring/v1/kek-id"))
	return &LocalWrapper{id: "local:" + hex.EncodeToString(mac.Sum(nil)[:8]), aead: aead}, nil
}

// ID returns "local:" and 16 hex digits derived from the KEK with
// HMAC-SHA-256. It identifies the KEK without revealing it.
func (w *LocalWrapper) ID() string { return w.id }

// Wrap encrypts key under the KEK, binding aad. ctx is not used. It
// never fails.
func (w *LocalWrapper) Wrap(_ context.Context, key, aad []byte) ([]byte, error) {
	ns := w.aead.NonceSize()
	out := make([]byte, 1+ns, 1+ns+len(key)+w.aead.Overhead())
	out[0] = localFormat
	_, _ = rand.Read(out[1:])                           // crypto/rand.Read never fails
	return w.aead.Seal(out, out[1:1+ns], key, aad), nil //nolint:gosec // G407 false positive: the nonce is read from crypto/rand above
}

// Unwrap decrypts a value made by [LocalWrapper.Wrap] with the same aad.
// It returns an error wrapping [ErrMalformed] when wrapped is too short or
// has an unknown format, and [ErrDecrypt] when authentication fails (a
// different KEK or aad, or a modified value). ctx is not used.
func (w *LocalWrapper) Unwrap(_ context.Context, wrapped, aad []byte) ([]byte, error) {
	ns := w.aead.NonceSize()
	if len(wrapped) < 1+ns+w.aead.Overhead() || wrapped[0] != localFormat {
		return nil, fmt.Errorf("%w: wrapped key", ErrMalformed)
	}
	key, err := w.aead.Open(nil, wrapped[1:1+ns], wrapped[1+ns:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return key, nil
}

// GenerateKEK returns a new random key-encryption key of [KEKSize]
// bytes, read from crypto/rand.
func GenerateKEK() []byte {
	k := make([]byte, KEKSize)
	_, _ = rand.Read(k) // crypto/rand.Read never fails
	return k
}

// EncodeKEK returns kek in standard base64 with padding, the form
// [ParseKEK] reads back: 44 characters for a 32-byte key.
func EncodeKEK(kek []byte) string { return base64.StdEncoding.EncodeToString(kek) }

// ParseKEK decodes a key-encryption key from text such as a key file or
// an environment variable: base64 in the standard or URL alphabet, padded
// or not, with surrounding white space ignored. It returns an error
// wrapping [ErrInvalidKEK] when s is not base64 of exactly [KEKSize]
// bytes or decodes to all zero bytes. The error never contains s.
func ParseKEK(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	encs := [...]*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding}
	for _, enc := range encs {
		k, err := enc.Strict().DecodeString(s)
		if err != nil || len(k) != KEKSize {
			continue
		}
		if bytes.Equal(k, make([]byte, KEKSize)) {
			return nil, fmt.Errorf("%w: all zero", ErrInvalidKEK)
		}
		return k, nil
	}
	return nil, fmt.Errorf("%w: want base64 of %d bytes", ErrInvalidKEK, KEKSize)
}
