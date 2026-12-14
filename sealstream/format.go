package sealstream

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	frameMax   = 64 << 10 // plaintext bytes in every frame but the last
	maxHeader  = 4096     // largest accepted JSON header
	dekSize    = 32
	saltSize   = 16
	headerV    = 1
	minMagic   = 4
	maxMagic   = 32
	payloadKey = "spaceman/bak/payload/v1" // HKDF info, fixed by the SMBAK1 format
	dekADLabel = "spaceman/bak/dek/v1|"    // data-key AAD prefix, fixed by the SMBAK1 format
)

// wireHeader is the JSON header of a sealed stream. Field names and order
// are part of the wire format.
type wireHeader struct {
	V          int    `json:"v"`
	Kind       string `json:"kind"`
	ID         string `json:"backup_id"`
	KEKID      string `json:"kek_id"`
	Salt       []byte `json:"salt"`
	WrappedDEK []byte `json:"wrapped_dek"`
}

// dekAAD is the associated data the data key is wrapped with.
func dekAAD(kind, id string) []byte {
	return []byte(dekADLabel + kind + "|" + id)
}

// headerHash is SHA-256(magic || BE32(len(header)) || header), the
// associated data of every frame.
func headerHash(magic string, header []byte) []byte {
	h := sha256.New()
	h.Write([]byte(magic))
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(header)))
	h.Write(l[:])
	h.Write(header)
	return h.Sum(nil)
}

// newAEAD derives the stream key HKDF-SHA256(dek, salt, payloadKey) and
// returns the ChaCha20-Poly1305 AEAD for it.
func newAEAD(dek, salt []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, dek, salt, payloadKey, chacha20poly1305.KeySize)
	if err != nil {
		return nil, fmt.Errorf("sealstream: derive stream key: %w", err)
	}
	defer clear(k)
	aead, err := chacha20poly1305.New(k)
	if err != nil {
		return nil, fmt.Errorf("sealstream: stream cipher: %w", err)
	}
	return aead, nil
}

// frameNonce is 3 zero bytes, the big-endian frame index in 8 bytes and
// one byte that is 1 for the final frame.
func frameNonce(i uint64, final bool) []byte {
	n := make([]byte, chacha20poly1305.NonceSize)
	binary.BigEndian.PutUint64(n[3:11], i)
	if final {
		n[11] = 1
	}
	return n
}
