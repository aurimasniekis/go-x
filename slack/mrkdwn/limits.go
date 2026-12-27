package mrkdwn

import (
	"strings"
	"unicode/utf8"
)

// MaxSource is the number of bytes of a body that [FromMarkdown] and
// [ToMarkdown] convert. The rest is dropped and the result ends with a line
// holding "…".
const MaxSource = 128 << 10

const (
	// maxDepth is the nesting depth of quotes and lists that is shown; deeper content stays at this depth.
	maxDepth = 8
	// maxInlineDepth is the nesting depth of styles and links that is shown; deeper ones keep only their text.
	maxInlineDepth = 6
)

// clean makes s valid UTF-8 without control characters other than tab and newline, with \n line ends, cut at
// MaxSource bytes (on a line end where possible). It reports whether it cut anything.
func clean(s string) (string, bool) {
	cut := false
	if len(s) > MaxSource {
		end := MaxSource
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end]
		if i := strings.LastIndexByte(s, '\n'); i > len(s)/2 {
			s = s[:i]
		}
		cut = true
	}
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r' || r == 0x2028 || r == 0x2029:
			return '\n'
		case r < 0x20 || (r >= 0x7f && r < 0xa0):
			return -1
		}
		return r
	}, s), cut
}
