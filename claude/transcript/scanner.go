package transcript

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
)

const (
	defaultMaxLine = 8 << 20
	readBufSize    = 64 << 10
)

// Option configures a [Scanner].
type Option func(*Scanner)

// WithMaxLine sets the longest line, in bytes without the newline, that
// the scanner decodes. Longer lines are skipped and counted by
// [Scanner.Skipped]; they never need more memory than the limit. The
// default is 8 MiB. Values below 1 keep the default.
func WithMaxLine(n int) Option {
	return func(s *Scanner) {
		if n > 0 {
			s.maxLine = n
		}
	}
}

// WithMaxBytes stops a scan once at least n bytes were consumed in it, at
// the end of the line that crossed the limit, so that a huge transcript
// is read in bounded steps: call [Scanner.All] again to continue. Zero
// or less means no limit, which is the default.
func WithMaxBytes(n int64) Option {
	return func(s *Scanner) { s.maxBytes = n }
}

// Scanner reads the records of a transcript from a byte offset.
//
// Only complete lines are consumed: a final line that has no newline yet,
// because Claude Code is still writing it, is left for a later scan, so
// [Scanner.Offset] always points at the start of a line and is safe to
// store and resume from. The scanner does not detect that the file was
// truncated or replaced: if it is shorter than the offset it yields
// nothing, and when it grows again the scan resumes at a place that may
// be in the middle of a line, so compare the file size with
// [Scanner.Offset] and start over (offset 0) when it is smaller. Lines that are not a JSON object, or longer
// than the line cap, are skipped and counted.
//
// A Scanner is not safe for concurrent use.
type Scanner struct {
	r        io.ReaderAt
	offset   int64
	maxLine  int
	maxBytes int64
	skipped  int
	// tail is how many bytes after offset were already read as an
	// unterminated line over the line cap, so the next scan does not
	// read them again.
	tail int64
}

// NewScanner returns a scanner over r that starts reading at byte offset
// from; use 0 for the start of the file, or the [Scanner.Offset] of an
// earlier scan. A negative from is treated as 0. Defaults: lines up to
// 8 MiB and no cap on bytes per scan; see [WithMaxLine] and
// [WithMaxBytes].
func NewScanner(r io.ReaderAt, from int64, opts ...Option) *Scanner {
	s := &Scanner{r: r, offset: max(from, 0), maxLine: defaultMaxLine}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Offset returns the byte offset just after the last line consumed: the
// place to resume from.
func (s *Scanner) Offset() int64 { return s.offset }

// Skipped returns how many lines were dropped so far because they were
// not valid records or exceeded the line cap.
func (s *Scanner) Skipped() int { return s.skipped }

// All returns an iterator over the records from the current offset up to
// the end of the data, or until the byte cap of [WithMaxBytes] is
// reached. It can be called again later to read what was appended since;
// the scanner continues from [Scanner.Offset].
//
// A read error ends the iteration with a final (zero Record, error)
// pair; the offset stays after the last line yielded, so the scan can be
// retried. Breaking out of the loop early is fine: the record that was
// being yielded counts as consumed.
func (s *Scanner) All() iter.Seq2[Record, error] {
	return func(yield func(Record, error) bool) {
		br := bufio.NewReaderSize(io.NewSectionReader(s.r, s.offset+s.tail, 1<<62), readBufSize)
		pre := s.tail
		var consumed int64
		for s.maxBytes <= 0 || consumed < s.maxBytes {
			line, size, complete, err := s.readLine(br, pre)
			pre = 0
			if err != nil {
				yield(Record{}, fmt.Errorf("transcript: read at offset %d: %w", s.offset, err))
				return
			}
			if !complete {
				s.tail = 0
				if size-1 > int64(s.maxLine) {
					s.tail = size // over the cap whatever follows: do not reread
				}
				return
			}
			s.tail = 0
			start := s.offset
			s.offset += size
			consumed += size
			if line == nil { // over the line cap
				s.skipped++
				continue
			}
			rec, err := decode(line)
			if err != nil {
				s.skipped++
				continue
			}
			rec.Offset, rec.Size = start, size
			if !yield(rec, nil) {
				return
			}
		}
	}
}

// readLine reads one line. It returns the line without its newline (nil
// when it is over the cap, or blank), its size including the newline, and
// whether it was complete. A line cut by the end of data is incomplete,
// and then size is the number of bytes of it that were read, including
// the pre bytes a previous scan already read (and found over the cap).
func (s *Scanner) readLine(br *bufio.Reader, pre int64) (line []byte, size int64, complete bool, err error) {
	var buf []byte
	tooLong := pre > 0
	size = pre
	for {
		chunk, rerr := br.ReadSlice('\n')
		size += int64(len(chunk))
		if !tooLong {
			buf = append(buf, chunk...)
			// A CRLF line carries two terminator bytes; the exact cap is
			// checked once the line is complete and trimmed.
			if len(buf)-2 > s.maxLine {
				tooLong, buf = true, nil
			}
		}
		switch {
		case rerr == nil:
			if tooLong {
				return nil, size, true, nil
			}
			buf = bytes.TrimSuffix(buf, []byte("\n"))
			buf = bytes.TrimSuffix(buf, []byte("\r"))
			if len(buf) > s.maxLine {
				return nil, size, true, nil
			}
			if len(buf) == 0 {
				buf = []byte{} // blank: counts as consumed, decodes as invalid
			}
			return buf, size, true, nil
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF):
			return nil, size, false, nil
		default:
			return nil, 0, false, fmt.Errorf("read line: %w", rerr)
		}
	}
}
