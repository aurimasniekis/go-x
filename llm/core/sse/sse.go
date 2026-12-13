// Package sse reads Server-Sent Events (text/event-stream) with a bound on
// event size, for provider adapters that stream model replies.
//
// Use [NewReader] and [Reader.Next], or [Events] for an iterator. A Reader
// is not safe for concurrent use.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
	"strconv"
)

// DefaultMaxEventSize is the event size limit used when none is given:
// 16 MiB.
const DefaultMaxEventSize = 16 << 20

// ErrEventTooLarge is returned when one event exceeds the reader's limit.
var ErrEventTooLarge = errors.New("sse: event too large")

// Event is one dispatched server-sent event.
type Event struct {
	// Name is the "event:" field; empty means the default "message".
	Name string
	// Data is the "data:" lines joined with newlines.
	Data string
	// ID is the last "id:" field seen in the stream so far.
	ID string
	// Retry is the "retry:" field in milliseconds, or zero.
	Retry int
}

// Reader reads events from a stream. The zero value is not usable; create
// one with [NewReader].
type Reader struct {
	br      *bufio.Reader
	max     int
	lastID  string
	started bool
}

// NewReader returns a Reader over r. An event whose fields exceed
// maxEventSize bytes in total makes Next fail with [ErrEventTooLarge]; zero
// or negative means [DefaultMaxEventSize].
func NewReader(r io.Reader, maxEventSize int) *Reader {
	if maxEventSize <= 0 {
		maxEventSize = DefaultMaxEventSize
	}
	return &Reader{br: bufio.NewReaderSize(r, 64<<10), max: maxEventSize}
}

// Next returns the next event. It returns io.EOF at a clean end of the
// stream. As the specification requires, an event cut off before its
// terminating blank line is discarded, so a truncated stream yields no
// partial event. As in the specification, a block without a data field is
// not dispatched (so an "event:" or "retry:" line alone yields nothing).
// Comments (lines starting with ":") are skipped. Lines end
// in LF or CRLF; a lone CR is not treated as a line break. Read errors are
// returned wrapped.
func (r *Reader) Next() (Event, error) {
	var (
		ev      Event
		data    bytes.Buffer
		hasData bool
		size    int
	)
	for {
		line, err := r.readLine(r.max - size)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return Event{}, io.EOF
			}
			return Event{}, err
		}
		size += len(line)
		if !r.started {
			r.started = true
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
		}
		if len(line) == 0 {
			if !hasData {
				// Nothing to dispatch (comment, id-only, event-only or
				// retry-only block): start afresh so the size limit
				// applies per dispatched event.
				ev, size = Event{}, 0
				continue
			}
			ev.Data = data.String()
			ev.ID = r.lastID
			return ev, nil
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			ev.Name = string(value)
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.Write(value)
			hasData = true
		case "id":
			if !bytes.Contains(value, []byte{0}) {
				r.lastID = string(value)
			}
		case "retry":
			if n, err := strconv.Atoi(string(value)); err == nil && n >= 0 {
				ev.Retry = n
			}
		}
	}
}

// readLine reads one line without its terminator, failing with
// [ErrEventTooLarge] if it would exceed limit bytes. A final line without
// a terminator at EOF is treated as incomplete (io.EOF).
func (r *Reader) readLine(limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > limit+2 {
			return nil, ErrEventTooLarge
		}
		switch {
		case err == nil:
			line = bytes.TrimSuffix(line, []byte("\n"))
			return bytes.TrimSuffix(line, []byte("\r")), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil, io.EOF
		default:
			return nil, fmt.Errorf("sse: reading stream: %w", err)
		}
	}
}

// Events returns an iterator over the events of r, bounded as in
// [NewReader]. It ends at a clean EOF and yields any other error once.
func Events(r io.Reader, maxEventSize int) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		rd := NewReader(r, maxEventSize)
		for {
			ev, err := rd.Next()
			if errors.Is(err, io.EOF) {
				return
			}
			if !yield(ev, err) || err != nil {
				return
			}
		}
	}
}
