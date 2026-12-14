package speech

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Defaults of [NewSplitter].
const (
	// DefaultMinSentence is the fewest runes a chunk must have before the
	// [Splitter] ends it at a sentence mark; shorter sentences are merged
	// with the next.
	DefaultMinSentence = 24
)

// SplitterOption configures [NewSplitter].
type SplitterOption func(*Splitter)

// WithMinLength sets the fewest runes a chunk must have before the
// splitter ends it at a sentence mark ("Hi." followed by a long sentence is
// spoken together). Default [DefaultMinSentence]; values below 1 count as 1.
func WithMinLength(n int) SplitterOption {
	return func(s *Splitter) { s.minLen = max(n, 1) }
}

// WithFirstClause lets the first chunk after a start or [Splitter.Flush]
// also end at a clause mark (a comma, semicolon, colon or dash followed by
// a space) once it has at least n runes, so speech can begin sooner.
// Default 0: off; n below 1 turns it off.
func WithFirstClause(n int) SplitterOption {
	return func(s *Splitter) { s.firstClause = max(n, 0) }
}

// Splitter cuts a stream of text, such as the output of a language model,
// into pieces to speak. Push the deltas as they arrive; each call returns
// the pieces completed so far. A piece ends at a sentence mark (. ! ? or an
// ellipsis, plus closing quotes and brackets) followed by whitespace,
// unless the word before the dot is a common abbreviation (Dr., e.g.) or a
// single initial; a line break always ends a piece; a piece shorter than the
// minimum is merged with the next. Decimal numbers such as 3.5 are never
// split. At the end of the text call [Splitter.Flush] for the remainder.
//
// A Splitter is not safe for concurrent use. The zero value is ready to use
// with the defaults.
type Splitter struct {
	minLen      int
	firstClause int
	buf         string
	emitted     bool // a piece was returned since the start or Flush

	// scanned and scannedRunes are where the last fruitless scan of buf
	// stopped, so the next Push resumes there instead of rescanning.
	scanned      int
	scannedRunes int
}

// NewSplitter returns a Splitter with the given options.
func NewSplitter(opts ...SplitterOption) *Splitter {
	s := &Splitter{}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Push adds text and returns the pieces that are complete, oldest first;
// the unfinished tail is kept for the next call. The pieces are trimmed and
// never empty.
func (s *Splitter) Push(delta string) []string {
	s.buf += delta
	minLen := s.minLen
	if minLen <= 0 {
		minLen = DefaultMinSentence
	}
	var out []string
	for {
		end := s.boundary(minLen)
		if end < 0 {
			return out
		}
		piece := strings.TrimSpace(s.buf[:end])
		s.buf = strings.TrimLeftFunc(s.buf[end:], unicode.IsSpace)
		s.scanned, s.scannedRunes = 0, 0
		if piece != "" {
			out = append(out, piece)
			s.emitted = true
		}
	}
}

// Flush returns the remaining text as a final piece, or nil when there is
// none, and restarts the splitter.
func (s *Splitter) Flush() []string {
	rest := strings.TrimSpace(s.buf)
	s.buf = ""
	s.scanned, s.scannedRunes = 0, 0
	s.emitted = false
	if rest == "" {
		return nil
	}
	return []string{rest}
}

// boundary returns the end offset of the first complete piece in the
// buffer, or -1.
func (s *Splitter) boundary(minLen int) int {
	runes := s.scannedRunes
	text := s.buf
	i := s.scanned
	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		runes++
		next := i + size
		switch {
		case r == '\n':
			if strings.TrimSpace(text[:i]) != "" {
				return i
			}
		case isSentenceMark(r):
			end := next
			for end < len(text) {
				c, cs := utf8.DecodeRuneInString(text[end:])
				if !isCloser(c) && !isSentenceMark(c) {
					break
				}
				end += cs
			}
			if end < len(text) && unicode.IsSpace(rune(text[end])) &&
				!isAbbreviation(text[:i+size], r) && utf8.RuneCountInString(text[:end]) >= minLen {
				return end
			}
		case s.firstClause > 0 && !s.emitted && isClauseMark(r):
			if next < len(text) && unicode.IsSpace(rune(text[next])) && runes >= s.firstClause {
				return next
			}
		}
		i = next
	}
	// A mark at the very end waits for the character after it, so resume
	// before the trailing run of marks and closers.
	j, r := len(text), runes
	for j > 0 {
		c, cs := utf8.DecodeLastRuneInString(text[:j])
		if !isSentenceMark(c) && !isCloser(c) && !isClauseMark(c) {
			break
		}
		j -= cs
		r--
	}
	s.scanned, s.scannedRunes = j, r
	return -1
}

func isSentenceMark(r rune) bool { return r == '.' || r == '!' || r == '?' || r == '…' }

func isClauseMark(r rune) bool { return r == ',' || r == ';' || r == ':' || r == '—' || r == '–' }

func isCloser(r rune) bool {
	switch r {
	case '"', '\'', ')', ']', '}', '”', '’', '»':
		return true
	}
	return false
}

// isAbbreviation reports whether the text, which ends with the sentence mark
// r, ends in an abbreviation or an initial rather than a sentence.
func isAbbreviation(text string, r rune) bool {
	if r != '.' {
		return false
	}
	word := strings.TrimSuffix(text, ".")
	if i := strings.LastIndexFunc(word, unicode.IsSpace); i >= 0 {
		word = word[i+1:]
	}
	word = strings.ToLower(strings.TrimLeft(word, "\"'([{"))
	switch word {
	case "mr", "mrs", "ms", "dr", "prof", "sr", "jr", "st", "vs", "e.g", "i.e", "cf":
		return true
	}
	// A single capital letter is an initial ("J. Smith").
	if utf8.RuneCountInString(word) == 1 {
		c, _ := utf8.DecodeRuneInString(word)
		return unicode.IsLetter(c)
	}
	return false
}
