package ulid

import "fmt"

// Crockford's base32 alphabets used for the text form.
const (
	upperAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	lowerAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"
)

// invalid marks bytes outside the alphabet in decodeTable.
const invalid = 0xff

// decodeTable maps an input byte to its 5-bit value, accepting both cases,
// or to invalid. It is a constant string, not a variable, so it cannot be
// modified; TestDecodeTable checks it against the alphabets.
const decodeTable = "" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\xff\xff\xff\xff\xff\xff" +
	"\xff\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\xff\x12\x13\xff\x14\x15\xff" +
	"\x16\x17\x18\x19\x1a\xff\x1b\x1c\x1d\x1e\x1f\xff\xff\xff\xff\xff" +
	"\xff\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\xff\x12\x13\xff\x14\x15\xff" +
	"\x16\x17\x18\x19\x1a\xff\x1b\x1c\x1d\x1e\x1f\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff" +
	"\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff"

// encode writes the 26-character text form of u into dst, which must be
// exactly EncodedLen bytes. The 128 bits are read as a 130-bit number with
// two leading zero bits, five bits per character, last character first.
func encode(dst []byte, u *ULID, alphabet string) {
	var buf uint32
	nbits := 0
	j := Len - 1
	for i := EncodedLen - 1; i >= 0; i-- {
		for nbits < 5 && j >= 0 {
			buf |= uint32(u[j]) << nbits
			nbits += 8
			j--
		}
		dst[i] = alphabet[buf&31]
		buf >>= 5
		nbits -= 5
	}
}

// appendEncoded appends the text form of u to b using alphabet.
func appendEncoded(b []byte, u *ULID, alphabet string) []byte {
	n := len(b)
	b = append(b, make([]byte, EncodedLen)...)
	encode(b[n:], u, alphabet)
	return b
}

// decode parses the 26-character text form s into u. The caller has
// checked the length.
func decode(u *ULID, s string) error {
	for i := range EncodedLen {
		if decodeTable[s[i]] == invalid {
			return fmt.Errorf("%w: %q at position %d", ErrInvalidCharacters, s[i], i)
		}
	}
	// The first character carries the two padding bits plus the top three
	// bits of the value, so it must be at most '7'.
	if decodeTable[s[0]] > 7 {
		return fmt.Errorf("%w: first character %q is greater than '7'", ErrOverflow, s[0])
	}
	var buf uint32
	nbits := 0
	j := Len - 1
	for i := EncodedLen - 1; i >= 0; i-- {
		buf |= uint32(decodeTable[s[i]]) << nbits
		nbits += 5
		if nbits >= 8 {
			u[j] = byte(buf)
			buf >>= 8
			nbits -= 8
			j--
		}
	}
	return nil
}
