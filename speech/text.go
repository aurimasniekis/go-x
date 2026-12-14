package speech

import (
	"regexp"
	"strings"
	"unicode"
)

// DefaultLinkText replaces web addresses in [Speakable] unless
// [WithLinkText] says otherwise.
const DefaultLinkText = "the link"

// TextOption configures [Speakable].
type TextOption func(*textConfig)

type textConfig struct {
	link string
}

// WithLinkText sets what [Speakable] says in place of a web address.
// Default [DefaultLinkText]; an empty string removes addresses.
func WithLinkText(s string) TextOption {
	return func(c *textConfig) { c.link = s }
}

var (
	reFence   = regexp.MustCompile("(?s)```.*?(```|$)")
	reImage   = regexp.MustCompile(`!\[([^\]]*)\]\([^)\s]*\)`)
	reMDLink  = regexp.MustCompile(`\[([^\]]+)\]\((?:https?://|mailto:)[^)\s]*\)`)
	reURL     = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>()]*[^\s<>().,;:!?'"]`)
	reBold    = regexp.MustCompile(`(\*\*|__)(\S|\S.*?\S)(\*\*|__)`)
	reItalic  = regexp.MustCompile(`(^|[\s(])(?:\*|_)(\S|\S[^*_\n]*?\S)(?:\*|_)($|[\s).,;:!?])`)
	reHeading = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	reBullet  = regexp.MustCompile(`(?m)^\s*(?:[-*+]|>)\s+`)
	reSpace   = regexp.MustCompile(`\s+`)
)

// Speakable cleans text so a speech synthesizer reads it naturally: web
// addresses become "the link" (see [WithLinkText]), Markdown links keep only
// their text, images keep their alt text, code blocks are dropped, inline
// code, emphasis marks, headings, list bullets and quote marks lose their
// Markdown syntax, and all whitespace becomes single spaces. It does not
// touch audio tags such as [laughs]; use [StripTags] for models that
// do not understand them.
func Speakable(s string, opts ...TextOption) string {
	cfg := textConfig{link: DefaultLinkText}
	for _, o := range opts {
		o(&cfg)
	}
	s = reFence.ReplaceAllString(s, " ")
	s = reImage.ReplaceAllString(s, "$1")
	s = reMDLink.ReplaceAllString(s, "$1")
	s = reURL.ReplaceAllLiteralString(s, cfg.link)
	s = reHeading.ReplaceAllString(s, "")
	s = reBullet.ReplaceAllString(s, "")
	s = reBold.ReplaceAllString(s, "$2")
	for range 2 { // the closing context of one match may open the next
		s = reItalic.ReplaceAllString(s, "$1$2$3")
	}
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// StripTags removes bracketed audio tags such as [laughs] or [whispering]
// and tidies the spaces they leave. Brackets that are never closed, that are longer than 512 runes, or that
// span a line break, are left alone.
func StripTags(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] == '[' {
			if j := closing(rs, i, '[', ']'); j > 0 {
				i = j
				continue
			}
		}
		b.WriteRune(rs[i])
	}
	return strings.TrimSpace(reSpace.ReplaceAllString(b.String(), " "))
}

// maxGroup bounds how far closing looks for a closing bracket, which keeps
// unbalanced input linear: a bracketed group longer than this is not a tag.
const maxGroup = 512

// closing returns the index of the bracket that closes the one at rs[i], or
// -1 when it is missing, a line break comes first or the group is longer
// than maxGroup runes.
func closing(rs []rune, i int, open, shut rune) int {
	depth := 0
	for j := i; j < len(rs) && j-i <= maxGroup; j++ {
		switch rs[j] {
		case open:
			depth++
		case shut:
			depth--
			if depth == 0 {
				return j
			}
		case '\n':
			return -1
		}
	}
	return -1
}

// Blank reports whether s carries no speech: it is empty once bracketed
// groups ([music], (silence)) are ignored and nothing but punctuation and
// spaces remains, as with "...". Recognizers use it to drop filler
// transcripts.
func Blank(s string) bool {
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; {
		case r == '[':
			if j := closing(rs, i, '[', ']'); j > 0 {
				i = j
				continue
			}
		case r == '(':
			if j := closing(rs, i, '(', ')'); j > 0 {
				i = j
				continue
			}
		case unicode.IsLetter(r), unicode.IsDigit(r):
			return false
		}
	}
	return true
}
