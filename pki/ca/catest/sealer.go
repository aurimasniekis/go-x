package catest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// ErrOpen is returned by [Sealer.Open] for a value that was sealed with
// another key or other additional data, or was changed.
var ErrOpen = errors.New("catest: cannot open")

// Sealer is an AES-256-GCM ca.Sealer with a random key that lives as long as
// the value. Use keyring's Sealer outside tests.
type Sealer struct {
	gcm cipher.AEAD
}

// NewSealer returns a Sealer with a new key. It panics only if the standard
// library refuses a 32-byte AES key, which it does not.
func NewSealer() *Sealer {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return &Sealer{gcm: gcm}
}

// Seal encrypts plaintext, bound to aad.
func (s *Sealer) Seal(aad, plaintext []byte) ([]byte, error) {
	// The nil nonce is required: the AEAD draws a random one itself.
	return s.gcm.Seal(nil, nil, plaintext, aad), nil //nolint:gosec // NewGCMWithRandomNonce takes no nonce
}

// Open reverses Seal. It returns [ErrOpen] when it cannot.
func (s *Sealer) Open(aad, sealed []byte) ([]byte, error) {
	out, err := s.gcm.Open(nil, nil, sealed, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOpen, err)
	}
	return out, nil
}
