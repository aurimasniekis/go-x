// Package wire frames the newline-delimited JSON that claude writes and
// reads.
package wire

import (
	"bufio"
	"errors"
	"fmt"
	"io"
)

// ErrTooLong reports a line longer than the Reader's limit.
var ErrTooLong = errors.New("wire: line too long")

// Reader splits a byte stream into newline-terminated lines.
//
// A Reader is not safe for concurrent use.
type Reader struct {
	r   *bufio.Reader
	max int
	err error
}

// NewReader returns a Reader of r whose lines may hold at most max bytes,
// not counting the newline. A max below 1 means 1.
func NewReader(r io.Reader, maxLen int) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 64<<10), max: max(maxLen, 1)}
}

// Next returns the next line without its trailing "\n". The returned
// slice belongs to the caller. A final line without a newline is returned
// before io.EOF. A line longer than the limit returns ErrTooLong; after
// any error, Next keeps returning it.
func (l *Reader) Next() ([]byte, error) {
	if l.err != nil {
		return nil, l.err
	}
	var line []byte
	for {
		chunk, err := l.r.ReadSlice('\n')
		line = append(line, chunk...)
		n := len(line)
		if err == nil {
			n--
		}
		if n > l.max {
			l.err = ErrTooLong
			return nil, l.err
		}
		switch {
		case err == nil:
			return line[:n], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		}
		l.err = io.EOF
		if !errors.Is(err, io.EOF) {
			l.err = fmt.Errorf("wire: read: %w", err)
		}
		if len(line) > 0 {
			return line, nil
		}
		return nil, l.err
	}
}
