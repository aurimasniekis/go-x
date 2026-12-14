package sealstream

import "errors"

// sentinel is an error that reports as another one: errors.Is matches
// both the sentinel and its parent.
type sentinel struct {
	msg    string
	parent error
}

func (e *sentinel) Error() string { return e.msg }
func (e *sentinel) Unwrap() error { return e.parent }

var (
	// ErrInvalid means a sealed stream is malformed, tampered with, or does
	// not belong where it was opened: a bad magic or header, a frame that
	// does not authenticate, a short non-final frame, data after the final
	// frame, a different kind or ID than wanted, or a data key that cannot
	// be unwrapped. [Open] and reads from its reader return errors that
	// match it.
	ErrInvalid = errors.New("sealstream: invalid sealed stream")

	// ErrTruncated means the stream ended early: inside the header, inside
	// a frame, or before the final frame. It is an [ErrInvalid] as well:
	// errors.Is(err, ErrInvalid) is true for it.
	ErrTruncated error = &sentinel{msg: "sealstream: sealed stream is truncated", parent: ErrInvalid}

	// ErrWrongKey means the stream's header names a key-encryption key with
	// another ID than the wrapper given to [Open]. It is returned before
	// any decryption is attempted, from a header that is not yet
	// authenticated, so it does not say the stream is damaged: try another
	// wrapper.
	ErrWrongKey = errors.New("sealstream: sealed under another key")

	// ErrInvalidHeader means a [Header] passed to [Seal] or [Open] cannot be
	// used: a magic outside 4 to 32 bytes, or, for [Seal], an empty Kind or
	// ID, a Kind or ID that is not valid UTF-8 (the header is JSON, which
	// cannot carry it unchanged), or a Kind and ID too long for the
	// 4096-byte header limit.
	ErrInvalidHeader = errors.New("sealstream: invalid header")

	// ErrInvalidOption means an option passed to [Seal] has an unusable
	// value, such as [WithRand] with a nil reader.
	ErrInvalidOption = errors.New("sealstream: invalid option")
)
