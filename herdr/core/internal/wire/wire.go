// Package wire is herdr-core's framed mode: the frame codec, the frame
// kinds and limits, and a splitter for the newline-delimited JSON that
// event channels carry.
//
// A frame is [channel u32 LE][kind u8][len u32 LE][payload], with a payload
// of at most MaxPayload bytes. Channel 0 carries JSON-RPC; other channels
// are attach and event streams.
package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Frame kinds.
const (
	// Data is payload bytes: a JSON-RPC message on channel 0, stream bytes
	// elsewhere.
	Data byte = 0
	// Credit is a u32 LE count of bytes the receiver consumed.
	Credit byte = 1
	// Close ends a channel: a JSON reason from the core, empty from a client.
	Close byte = 2
	// Resize is u16 LE cols and u16 LE rows.
	Resize byte = 3
	// Focus is one byte: 1 gained focus, 0 lost it.
	Focus byte = 4
	// Facts is the viewer's JSON display facts.
	Facts byte = 5
	// AutomaticInput is terminal-generated reply bytes, not human input.
	AutomaticInput byte = 6
	// SizeControl is u16 LE cols, u16 LE rows and a flags byte (bit 0: this
	// viewer leads).
	SizeControl byte = 7
)

// Limits.
const (
	// HeaderSize is the size of a frame header.
	HeaderSize = 9
	// MaxPayload is the largest payload a frame may carry.
	MaxPayload = 16 << 20
	// Window is the credit a stream starts with.
	Window = 256 << 10
)

// ErrFrame reports a malformed frame.
var ErrFrame = errors.New("wire: malformed frame")

// Frame is one decoded frame.
type Frame struct {
	Channel uint32
	Kind    byte
	Payload []byte
}

// Append appends the encoding of a frame to b. It returns an error wrapping
// ErrFrame if payload is larger than MaxPayload.
func Append(b []byte, channel uint32, kind byte, payload []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return b, fmt.Errorf("%w: payload of %d bytes exceeds %d", ErrFrame, len(payload), MaxPayload)
	}
	b = binary.LittleEndian.AppendUint32(b, channel)
	b = append(b, kind)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(payload)))
	return append(b, payload...), nil
}

// Read reads one frame from r. It returns io.EOF on a clean end between
// frames, io.ErrUnexpectedEOF for a frame cut short and an error wrapping
// ErrFrame for a length over MaxPayload.
func Read(r io.Reader) (Frame, error) {
	var h [HeaderSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return Frame{}, err //nolint:wrapcheck // io.EOF must stay unwrapped for callers comparing it
	}
	f, n, err := DecodeHeader(h[:])
	if err != nil {
		return Frame{}, err
	}
	// Grow with what arrives rather than trusting the header's length up
	// front: a short stream never costs a 16 MiB allocation.
	var buf bytes.Buffer
	buf.Grow(min(n, 64<<10))
	got, err := io.CopyN(&buf, r, int64(n))
	if got < int64(n) {
		if err == nil || errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return Frame{}, err
	}
	f.Payload = buf.Bytes()
	return f, nil
}

// DecodeHeader decodes a frame header from the first HeaderSize bytes of h
// and returns the frame without payload and the payload length.
func DecodeHeader(h []byte) (Frame, int, error) {
	if len(h) < HeaderSize {
		return Frame{}, 0, fmt.Errorf("%w: short header", ErrFrame)
	}
	n := binary.LittleEndian.Uint32(h[5:9])
	if n > MaxPayload {
		return Frame{}, 0, fmt.Errorf("%w: payload of %d bytes exceeds %d", ErrFrame, n, MaxPayload)
	}
	return Frame{Channel: binary.LittleEndian.Uint32(h[0:4]), Kind: h[4]}, int(n), nil
}

// U32 encodes a CREDIT payload.
func U32(n uint32) []byte {
	return binary.LittleEndian.AppendUint32(nil, n)
}

// Size encodes a RESIZE payload.
func Size(cols, rows uint16) []byte {
	b := binary.LittleEndian.AppendUint16(nil, cols)
	return binary.LittleEndian.AppendUint16(b, rows)
}

// ParseSize decodes a RESIZE payload, or the size part of a SIZE_CONTROL
// payload, with its flags byte (zero for RESIZE).
func ParseSize(p []byte) (cols, rows uint16, flags byte, err error) {
	if len(p) < 4 {
		return 0, 0, 0, fmt.Errorf("%w: size payload of %d bytes", ErrFrame, len(p))
	}
	cols = binary.LittleEndian.Uint16(p[0:2])
	rows = binary.LittleEndian.Uint16(p[2:4])
	if len(p) > 4 {
		flags = p[4]
	}
	return cols, rows, flags, nil
}

// Lines reassembles newline-terminated lines from chunks that may split
// them anywhere. The zero Lines is ready to use; Max, when positive,
// bounds the length of a line. A Lines is not safe for concurrent use.
type Lines struct {
	// Max is the longest line accepted, newline excluded; zero means no
	// limit.
	Max int

	buf  []byte
	tail int // bytes after the last newline written
}

// ErrLineTooLong reports a line longer than Lines.Max.
var ErrLineTooLong = errors.New("wire: line too long")

// Write adds a chunk. It returns ErrLineTooLong once the unfinished line
// grows past Max; the Lines is then reset.
func (l *Lines) Write(p []byte) error {
	l.buf = append(l.buf, p...)
	if i := bytes.LastIndexByte(p, '\n'); i >= 0 {
		l.tail = len(p) - i - 1
	} else {
		l.tail += len(p)
	}
	if l.Max > 0 && l.tail > l.Max {
		l.buf = nil
		l.tail = 0
		return ErrLineTooLong
	}
	return nil
}

// Next returns the next complete line without its newline, and false when
// no complete line is buffered. Empty lines are skipped. The returned slice
// is valid until the next call to Write.
func (l *Lines) Next() ([]byte, bool) {
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return nil, false
		}
		line := l.buf[:i]
		l.buf = l.buf[i+1:]
		if len(line) == 0 {
			continue
		}
		if len(l.buf) == 0 {
			l.buf = nil
		}
		return line, true
	}
}

// Pending reports how many bytes of an unfinished line are buffered.
func (l *Lines) Pending() int {
	return len(l.buf)
}
