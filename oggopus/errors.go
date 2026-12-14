package oggopus

import "errors"

var (
	// ErrInvalidOgg means the input is not a well-formed Ogg Opus stream:
	// a bad capture pattern, version or CRC, a truncated page, an oversized
	// packet, a malformed header or a packet the Opus decoder rejects.
	ErrInvalidOgg = errors.New("oggopus: invalid ogg stream")
	// ErrNotOpus means the input is valid Ogg but holds no Opus stream, for
	// example an Ogg Vorbis file.
	ErrNotOpus = errors.New("oggopus: no opus stream")
	// ErrUnsupported means the Opus stream uses a feature the module does not
	// handle: a channel mapping family other than 0, or more than two channels.
	ErrUnsupported = errors.New("oggopus: unsupported opus stream")
	// ErrTooLong means the decoded audio would exceed the limit set with
	// [WithMaxDuration].
	ErrTooLong = errors.New("oggopus: audio too long")
	// ErrInvalidOption means an option or the input PCM has an invalid value,
	// such as a non-positive sample rate or a bitrate out of range.
	ErrInvalidOption = errors.New("oggopus: invalid option")
)
