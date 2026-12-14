package elevenlabs

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/speech"
)

// tagStripper removes audio tags such as [laughs] from streamed text for
// models that cannot speak them. A tag split across two writes is held back
// until it is complete. Not safe for concurrent use.
type tagStripper struct{ pending string }

// push returns s without tags; whitespace at its ends is kept so pieces still
// join into words.
func (t *tagStripper) push(s string) string {
	s = t.pending + s
	t.pending = ""
	if i := strings.LastIndexByte(s, '['); i >= 0 {
		tail := s[i:]
		if !strings.ContainsAny(tail, "]\n") && utf8.RuneCountInString(tail) <= 512 {
			t.pending, s = tail, s[:i]
		}
	}
	return stripKeepEdges(s)
}

// flush returns what is held back, stripped.
func (t *tagStripper) flush() string {
	p := t.pending
	t.pending = ""
	return stripKeepEdges(p)
}

func stripKeepEdges(s string) string {
	if !strings.Contains(s, "[") {
		return s
	}
	out := speech.StripTags(s)
	if out == "" {
		return ""
	}
	if r, _ := utf8.DecodeRuneInString(s); unicode.IsSpace(r) {
		out = " " + out
	}
	if r, _ := utf8.DecodeLastRuneInString(s); unicode.IsSpace(r) {
		out += " "
	}
	return out
}
