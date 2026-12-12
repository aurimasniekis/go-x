package ulid

import (
	"bytes"
	"crypto/rand"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

// Size constants.
const (
	// Len is the length of a ULID in bytes.
	Len = 16
	// EncodedLen is the length of a ULID in its text form.
	EncodedLen = 26
	// MaxTimestamp is the largest timestamp a ULID can hold, in Unix
	// milliseconds (year 10889).
	MaxTimestamp uint64 = 1<<48 - 1
)

// Errors returned when parsing or decoding. They are wrapped with details,
// so compare with [errors.Is].
var (
	// ErrInvalidLength means the input is not 26 characters (text) or
	// 16 bytes (binary) long.
	ErrInvalidLength = errors.New("ulid: invalid length")
	// ErrInvalidCharacters means the input contains a character outside
	// Crockford's base32 alphabet.
	ErrInvalidCharacters = errors.New("ulid: invalid characters")
	// ErrOverflow means the text form encodes a value larger than 128 bits
	// (its first character is greater than '7').
	ErrOverflow = errors.New("ulid: value overflows 128 bits")
	// ErrScanType means a database value has a type a ULID or ID cannot be
	// scanned from.
	ErrScanType = errors.New("ulid: unsupported scan type")
)

// ULID is a 128-bit identifier: a 48-bit big-endian Unix timestamp in
// milliseconds followed by 80 bits of randomness. The zero value is the
// all-zero ULID "00000000000000000000000000".
type ULID [Len]byte

// New returns a ULID for the current time with 80 bits of fresh randomness
// from crypto/rand. It keeps no state: ULIDs created in the same
// millisecond are not ordered relative to each other. Use a [Generator]
// for monotonic ULIDs.
func New() ULID {
	var u ULID
	u.setTime(timestamp(time.Now()))
	randomRead(u[6:])
	return u
}

// randomRead fills b from crypto/rand. Since Go 1.24 crypto/rand.Read
// never returns an error; it crashes the program if the OS fails to
// provide randomness, which is the only safe response.
func randomRead(b []byte) {
	_, _ = rand.Read(b)
}

// timestamp converts t to Unix milliseconds. It panics if t is outside
// the range a ULID can represent; callers document this.
func timestamp(t time.Time) uint64 {
	ms := t.UnixMilli()
	if ms < 0 || uint64(ms) > MaxTimestamp {
		panic(fmt.Sprintf("ulid: time %s is outside the range a ULID can hold (1970 to year 10889)", t.UTC().Format(time.RFC3339)))
	}
	return uint64(ms)
}

func (u *ULID) setTime(ms uint64) {
	u[0] = byte(ms >> 40)
	u[1] = byte(ms >> 32)
	u[2] = byte(ms >> 24)
	u[3] = byte(ms >> 16)
	u[4] = byte(ms >> 8)
	u[5] = byte(ms)
}

// Parse parses the 26-character text form of a ULID. It accepts upper and
// lower case and rejects characters outside the alphabet and values that
// overflow 128 bits.
func Parse(s string) (ULID, error) {
	var u ULID
	if len(s) != EncodedLen {
		return u, fmt.Errorf("%w: got %d characters, want %d", ErrInvalidLength, len(s), EncodedLen)
	}
	if err := decode(&u, s); err != nil {
		return ULID{}, err
	}
	return u, nil
}

// MustParse is like [Parse] but panics if s is not a valid ULID. Use it
// only for constants in code and tests, where invalid input is a
// programming error.
func MustParse(s string) ULID {
	u, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

// String returns the canonical 26-character uppercase text form.
func (u ULID) String() string {
	var b [EncodedLen]byte
	encode(b[:], &u, upperAlphabet)
	return string(b[:])
}

// Timestamp returns the time component in Unix milliseconds.
func (u ULID) Timestamp() uint64 {
	return uint64(u[0])<<40 | uint64(u[1])<<32 | uint64(u[2])<<24 |
		uint64(u[3])<<16 | uint64(u[4])<<8 | uint64(u[5])
}

// Time returns the time component as a [time.Time] in the local location.
func (u ULID) Time() time.Time {
	return time.UnixMilli(int64(u.Timestamp()))
}

// Compare returns -1, 0 or +1 depending on whether u sorts before, equal
// to or after other. The order matches the order of the text forms.
func (u ULID) Compare(other ULID) int {
	return bytes.Compare(u[:], other[:])
}

// IsZero reports whether u is the zero ULID.
func (u ULID) IsZero() bool {
	return u == ULID{}
}

// AppendText appends the canonical text form to b. It implements
// [encoding.TextAppender].
func (u ULID) AppendText(b []byte) ([]byte, error) {
	return appendEncoded(b, &u, upperAlphabet), nil
}

// MarshalText returns the canonical text form. It implements
// [encoding.TextMarshaler].
func (u ULID) MarshalText() ([]byte, error) {
	return u.AppendText(make([]byte, 0, EncodedLen))
}

// UnmarshalText parses the text form, as [Parse] does. It implements
// [encoding.TextUnmarshaler].
func (u *ULID) UnmarshalText(text []byte) error {
	parsed, err := Parse(string(text))
	if err != nil {
		return err
	}
	*u = parsed
	return nil
}

// AppendBinary appends the 16 raw bytes to b. It implements
// [encoding.BinaryAppender].
func (u ULID) AppendBinary(b []byte) ([]byte, error) {
	return append(b, u[:]...), nil
}

// MarshalBinary returns the 16 raw bytes. It implements
// [encoding.BinaryMarshaler].
func (u ULID) MarshalBinary() ([]byte, error) {
	return u.AppendBinary(make([]byte, 0, Len))
}

// UnmarshalBinary sets u from 16 raw bytes. It implements
// [encoding.BinaryUnmarshaler].
func (u *ULID) UnmarshalBinary(data []byte) error {
	if len(data) != Len {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrInvalidLength, len(data), Len)
	}
	copy(u[:], data)
	return nil
}

// Scan implements [database/sql.Scanner]. It accepts the text form as a
// string or []byte, the 16 raw bytes as []byte, and NULL, which leaves the
// zero ULID; use [database/sql.Null] to tell NULL apart.
func (u *ULID) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*u = ULID{}
		return nil
	case string:
		return u.UnmarshalText([]byte(v))
	case []byte:
		if len(v) == Len {
			return u.UnmarshalBinary(v)
		}
		return u.UnmarshalText(v)
	default:
		return fmt.Errorf("%w: %T", ErrScanType, src)
	}
}

// Value implements [database/sql/driver.Valuer]. It stores the canonical
// text form, which sorts the same way in every database.
func (u ULID) Value() (driver.Value, error) {
	return u.String(), nil
}
