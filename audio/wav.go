package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// Errors returned by [DecodeWAV] and [WAVWriter]; test them with [errors.Is].
var (
	// ErrNotWAV means the input is not a well-formed RIFF/WAVE file: a bad or
	// truncated header, or a missing fmt or data chunk.
	ErrNotWAV = errors.New("audio: not a WAV file")
	// ErrUnsupportedFormat means the file is WAV but not integer 16-bit PCM
	// with a positive sample rate.
	ErrUnsupportedFormat = errors.New("audio: unsupported WAV format")
	// ErrWriterClosed is returned by [WAVWriter.Write] after
	// [WAVWriter.Close].
	ErrWriterClosed = errors.New("audio: WAV writer is closed")
	// ErrTooLarge is returned by [WAVWriter.Write] when the data would not
	// fit in the 32-bit sizes of a WAV file.
	ErrTooLarge = errors.New("audio: WAV data exceeds 4 GiB")
)

const (
	wavHeaderLen   = 44
	wavUnknownSize = math.MaxUint32
	wavFormatPCM   = 1
	wavFormatExt   = 0xFFFE
)

// wavHeader builds the canonical 44-byte header of a mono 16-bit PCM file
// whose data chunk is dataLen bytes (riff size is derived from it unless
// unknown).
func wavHeader(rate int, dataLen uint32, unknown bool) []byte {
	h := make([]byte, wavHeaderLen)
	copy(h[0:], "RIFF")
	riff := dataLen + 36
	if unknown {
		riff = wavUnknownSize
		dataLen = wavUnknownSize
	}
	binary.LittleEndian.PutUint32(h[4:], riff)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], wavFormatPCM)
	binary.LittleEndian.PutUint16(h[22:], 1)
	binary.LittleEndian.PutUint32(h[24:], uint32(max(rate, 0)))
	binary.LittleEndian.PutUint32(h[28:], uint32(max(rate, 0)*2))
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], dataLen)
	return h
}

// WAV returns the audio as a complete mono 16-bit PCM WAV file.
func (p PCM) WAV() []byte {
	data := p.Bytes()
	return append(wavHeader(p.Rate, uint32(len(data)), false), data...)
}

// Sample rates [DecodeWAV] accepts. Anything outside is rejected as
// [ErrUnsupportedFormat], so a hostile file cannot make a later
// [PCM.Resample] allocate an absurd amount.
const (
	MinWAVRate = 1000
	MaxWAVRate = 384000
)

// DecodeWAV parses a WAV file holding integer 16-bit PCM (plain or
// WAVE_FORMAT_EXTENSIBLE) with any number of channels; channels are
// downmixed to mono by averaging. Unknown chunks are skipped. A data chunk
// whose declared size exceeds the bytes present (a file from a writer that
// was never closed, or one cut short) is read up to the end of the input,
// and a trailing partial frame is dropped.
//
// It returns an error wrapping [ErrNotWAV] for malformed input and
// [ErrUnsupportedFormat] for other encodings (float, 8-bit, 24-bit,
// compressed) and for sample rates outside [MinWAVRate]..[MaxWAVRate]. It never panics, whatever the input.
func DecodeWAV(b []byte) (PCM, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return PCM{}, fmt.Errorf("%w: missing RIFF/WAVE header", ErrNotWAV)
	}
	var (
		rate, channels int
		haveFmt        bool
	)
	rest := b[12:]
	for len(rest) >= 8 {
		id := string(rest[0:4])
		size := int64(binary.LittleEndian.Uint32(rest[4:]))
		body := rest[8:]
		if size > int64(len(body)) {
			size = int64(len(body))
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return PCM{}, fmt.Errorf("%w: fmt chunk is %d bytes", ErrNotWAV, size)
			}
			f := body[:size]
			tag := binary.LittleEndian.Uint16(f[0:])
			if tag == wavFormatExt && size >= 26 {
				tag = binary.LittleEndian.Uint16(f[24:])
			}
			channels = int(binary.LittleEndian.Uint16(f[2:]))
			rate = int(binary.LittleEndian.Uint32(f[4:]))
			bits := binary.LittleEndian.Uint16(f[14:])
			if tag != wavFormatPCM || bits != 16 || channels < 1 || rate < MinWAVRate || rate > MaxWAVRate {
				return PCM{}, fmt.Errorf("%w: format %#x, %d bits, %d channels, %d Hz", ErrUnsupportedFormat, tag, bits, channels, rate)
			}
			haveFmt = true
		case "data":
			if !haveFmt {
				return PCM{}, fmt.Errorf("%w: data chunk before fmt chunk", ErrNotWAV)
			}
			return decodeData(body[:size], rate, channels), nil
		}
		adv := 8 + size + size&1
		if adv > int64(len(rest)) {
			break
		}
		rest = rest[adv:]
	}
	if !haveFmt {
		return PCM{}, fmt.Errorf("%w: no fmt chunk", ErrNotWAV)
	}
	return PCM{}, fmt.Errorf("%w: no data chunk", ErrNotWAV)
}

func decodeData(data []byte, rate, channels int) PCM {
	frames := len(data) / (2 * channels)
	out := make([]int16, frames)
	for i := range out {
		off := i * 2 * channels
		if channels == 1 {
			out[i] = int16(binary.LittleEndian.Uint16(data[off:]))
			continue
		}
		var sum int
		for c := range channels {
			sum += int(int16(binary.LittleEndian.Uint16(data[off+2*c:])))
		}
		out[i] = int16(sum / channels)
	}
	return PCM{Rate: rate, Samples: out}
}

// WAVWriter writes mono 16-bit PCM WAV to a seekable destination while the
// audio is still arriving, such as a file used to record a call. The header
// is written with unknown sizes on the first write and patched by
// [WAVWriter.Flush] and [WAVWriter.Close]; until then readers that accept
// unknown sizes (including [DecodeWAV]) read to the end of the file.
//
// Errors are sticky: after a failed write every later call returns the same
// error. A WAVWriter is not safe for concurrent use. The zero value is not
// usable; create one with [NewWAVWriter].
type WAVWriter struct {
	w       io.WriteSeeker
	rate    int
	n       int64
	started bool
	closed  bool
	err     error
}

// NewWAVWriter returns a writer of mono 16-bit WAV at rate hertz. It does no
// I/O until the first Write, Flush or Close. The caller keeps ownership of
// w: Close does not close it.
func NewWAVWriter(w io.WriteSeeker, rate int) *WAVWriter {
	return &WAVWriter{w: w, rate: rate}
}

func (w *WAVWriter) start() error {
	if w.started || w.err != nil {
		return w.err
	}
	w.started = true
	if _, err := w.w.Write(wavHeader(w.rate, 0, true)); err != nil {
		w.err = fmt.Errorf("audio: write WAV header: %w", err)
	}
	return w.err
}

// Write appends samples. It returns [ErrWriterClosed] after Close,
// [ErrTooLarge] if the file would exceed what WAV can describe, or the
// error of the destination.
func (w *WAVWriter) Write(samples []int16) error {
	if w.closed {
		return ErrWriterClosed
	}
	if err := w.start(); err != nil {
		return err
	}
	if w.n+2*int64(len(samples)) > math.MaxUint32-36 {
		return ErrTooLarge
	}
	if _, err := w.w.Write(PCM{Samples: samples}.Bytes()); err != nil {
		w.err = fmt.Errorf("audio: write WAV data: %w", err)
		return w.err
	}
	w.n += 2 * int64(len(samples))
	return nil
}

// Flush patches the sizes in the header to cover everything written so far
// and restores the write position, so the file is a valid WAV at this point
// and writing can continue.
func (w *WAVWriter) Flush() error {
	if err := w.start(); err != nil {
		return err
	}
	pos, err := w.w.Seek(0, io.SeekCurrent)
	if err != nil {
		w.err = fmt.Errorf("audio: patch WAV header: %w", err)
		return w.err
	}
	h := wavHeader(w.rate, uint32(w.n), false)
	for _, p := range [...]struct {
		off int64
		b   []byte
	}{{4, h[4:8]}, {40, h[40:44]}} {
		if _, err := w.w.Seek(p.off, io.SeekStart); err != nil {
			w.err = fmt.Errorf("audio: patch WAV header: %w", err)
			return w.err
		}
		if _, err := w.w.Write(p.b); err != nil {
			w.err = fmt.Errorf("audio: patch WAV header: %w", err)
			return w.err
		}
	}
	if _, err := w.w.Seek(pos, io.SeekStart); err != nil {
		w.err = fmt.Errorf("audio: patch WAV header: %w", err)
		return w.err
	}
	return nil
}

// Close writes the final sizes (see [WAVWriter.Flush]) and rejects further
// writes. Closing twice is a no-op that returns nil. It does not close the
// underlying destination.
func (w *WAVWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.Flush()
}
