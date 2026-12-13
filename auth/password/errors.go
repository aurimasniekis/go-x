package password

import (
	"errors"
	"strconv"
)

// Sentinel errors. Callers branch on them with [errors.Is]; the typed
// [TooShortError] and [TooLongError] also match [ErrTooShort] and
// [ErrTooLong] and carry the limit for a message to the user. No error
// returned by this package contains the password or the stored hash.
var (
	// ErrTooShort reports a password with fewer characters than the
	// minimum. Returned by [Hasher.Normalize] and [Hasher.Hash] as a
	// [*TooShortError]; [Hasher.Verify] never returns it, so raising the
	// minimum does not lock out existing users.
	ErrTooShort = errors.New("password: too short")

	// ErrTooLong reports a password longer than the maximum, before or
	// after normalization. It is returned as a [*TooLongError] by
	// [Hasher.Normalize], [Hasher.Hash] and [Hasher.Verify]. Passwords are
	// never truncated.
	ErrTooLong = errors.New("password: too long")

	// ErrInvalidCharacters reports a password that is not valid UTF-8,
	// contains a NUL byte, or (only for [Hasher.Normalize] and
	// [Hasher.Hash]) an unassigned Unicode code point. Verify returns it
	// for invalid UTF-8 and NUL only.
	ErrInvalidCharacters = errors.New("password: invalid characters")

	// ErrMalformedHash reports a stored string that is not a well-formed,
	// canonical Argon2id PHC string. Returned by [Hasher.Verify]; it
	// usually means the stored value is corrupt.
	ErrMalformedHash = errors.New("password: malformed hash")

	// ErrUnsupportedHash reports a stored PHC string that is well-formed
	// but uses another algorithm (argon2i, argon2d, bcrypt, ...), another
	// Argon2 version than 19 (0x13), or parameters outside the bounds that
	// [Params.Validate] accepts. Returned by [Hasher.Verify]; an
	// application migrating from another scheme branches on it to call
	// its legacy verifier.
	ErrUnsupportedHash = errors.New("password: unsupported hash")

	// ErrInvalidConfig reports parameters or options out of range.
	// Returned by [New], [Params.Validate] and [Calibrate].
	ErrInvalidConfig = errors.New("password: invalid configuration")
)

// TooShortError is the error returned for a password with fewer than Min
// characters (Unicode code points after NFKC normalization). It matches
// [ErrTooShort] with [errors.Is].
type TooShortError struct {
	// Min is the minimum number of characters the [Hasher] requires.
	Min int
}

// Error returns a message that names the minimum, suitable to show to the
// user.
func (e *TooShortError) Error() string {
	return "password: shorter than " + strconv.Itoa(e.Min) + " characters"
}

// Is reports whether target is [ErrTooShort].
func (*TooShortError) Is(target error) bool { return target == ErrTooShort }

// TooLongError is the error returned for a password longer than Max bytes
// of UTF-8, before or after NFKC normalization. It matches [ErrTooLong]
// with [errors.Is].
type TooLongError struct {
	// Max is the maximum length in bytes the [Hasher] accepts.
	Max int
}

// Error returns a message that names the maximum, suitable to show to the
// user.
func (e *TooLongError) Error() string {
	return "password: longer than " + strconv.Itoa(e.Max) + " bytes"
}

// Is reports whether target is [ErrTooLong].
func (*TooLongError) Is(target error) bool { return target == ErrTooLong }
