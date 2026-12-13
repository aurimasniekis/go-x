package keyring

import (
	"encoding/binary"
	"fmt"
)

// Formats of the values the keyring produces. Both start with a format
// byte and the key version (big-endian uint32), so that a stored value
// names the key it needs without being opened.
const (
	// SealOverhead is how many bytes [Keyring.Seal] adds to a plaintext:
	// 1 format byte, 4 version bytes, a 12-byte nonce and a 16-byte tag.
	SealOverhead = sealHeader + nonceSize + tagOverhead
	// TagSize is the length of a MAC tag from [Keyring.MAC]: 1 format
	// byte, 4 version bytes and a 32-byte HMAC-SHA-256.
	TagSize = versionHeader + macSize

	formatV1      = 0x01
	versionHeader = 1 + 4
	sealHeader    = versionHeader
	nonceSize     = 12
	tagOverhead   = 16
	macSize       = 32
)

// SealedVersion returns the key version a value from [Keyring.Seal] was
// sealed with, without opening it. A background job uses it to find values
// to reseal, and to check that no value still needs a version before
// retiring it. It returns an error wrapping [ErrMalformed] when sealed is
// shorter than [SealOverhead], has an unknown format or names version 0.
func SealedVersion(sealed []byte) (uint32, error) {
	if len(sealed) < SealOverhead {
		return 0, fmt.Errorf("%w: sealed value of %d bytes", ErrMalformed, len(sealed))
	}
	return headerVersion(sealed, "sealed value")
}

// TagVersion returns the key version a tag from [Keyring.MAC] was made
// with. It returns an error wrapping [ErrMalformed] when tag is not
// [TagSize] bytes, has an unknown format or names version 0.
func TagVersion(tag []byte) (uint32, error) {
	if len(tag) != TagSize {
		return 0, fmt.Errorf("%w: tag of %d bytes, want %d", ErrMalformed, len(tag), TagSize)
	}
	return headerVersion(tag, "tag")
}

// headerVersion parses the format byte and version of b, which is at least
// versionHeader bytes long.
func headerVersion(b []byte, what string) (uint32, error) {
	if b[0] != formatV1 {
		return 0, fmt.Errorf("%w: %s format %#x", ErrMalformed, what, b[0])
	}
	v := binary.BigEndian.Uint32(b[1:versionHeader])
	if v == 0 {
		return 0, fmt.Errorf("%w: %s version 0", ErrMalformed, what)
	}
	return v, nil
}

// putHeader writes the format byte and version into b[:versionHeader].
func putHeader(b []byte, version uint32) {
	b[0] = formatV1
	binary.BigEndian.PutUint32(b[1:versionHeader], version)
}
