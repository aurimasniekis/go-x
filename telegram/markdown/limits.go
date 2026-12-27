package markdown

import (
	"strings"
	"unicode/utf8"
)

// Telegram's size limits, in UTF-16 code units.
const (
	// MessageLimit is Telegram's text limit of one message, after entity parsing.
	MessageLimit = 4096
	// CaptionLimit is Telegram's text limit of a media caption.
	CaptionLimit = 1024
	// DefaultMaxParts is the number of messages one body is split into at most
	// when Options.MaxParts is 0.
	DefaultMaxParts = 4
)

// Limits bound the work a hostile body can cause. A zero or negative field
// means its default, so the zero Limits value is the default. Pass it to Parse
// with WithLimits. All counts are per body unless noted.
type Limits struct {
	// Source is the number of bytes of a body that are parsed; the rest is
	// dropped and the document is marked truncated. Default 131072.
	Source int
	// Indent is the last column at which a list, quote or footnote can start,
	// which bounds how deep they nest over several lines; one further right is
	// text. Code keeps its indentation. Default 64.
	Indent int
	// Markers is the number of block markers (>, -, 1., [^n]:) that can open a
	// quote, list or footnote on one line; further ones are text. Default 16.
	Markers int
	// Delimiters is the number of emphasis delimiters (*, _, ~) in one
	// paragraph, heading or table cell beyond which all of them are text.
	// Default 256.
	Delimiters int
	// Brackets is the number of link brackets ([) in one paragraph, heading
	// or table cell beyond which all of them are text; goldmark is quadratic
	// in unclosed links. Default 256.
	Brackets int
	// Footnotes is the number of footnote definitions ("[^n]: text") kept;
	// later definitions show as ordinary text. goldmark is quadratic in the
	// number of definitions. Default 256.
	Footnotes int
	// Cells is the number of empty table cells added to fill rows shorter than
	// their header. A table that needs more shows as ordinary text; cells
	// written in the body don't count. Default 4096.
	Cells int
	// Depth is the nesting depth of block containers (lists, quotes, details)
	// kept in the AST; deeper content is lifted into the deepest kept
	// container. Default 8.
	Depth int
	// InlineDepth is the nesting depth of inline styles kept in the AST;
	// deeper styles are dropped (their text stays). Default 6.
	InlineDepth int
}

func (l Limits) withDefaults() Limits {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&l.Source, 128<<10)
	def(&l.Indent, 64)
	def(&l.Markers, 16)
	def(&l.Delimiters, 256)
	def(&l.Brackets, 256)
	def(&l.Footnotes, 256)
	def(&l.Cells, 4096)
	def(&l.Depth, 8)
	def(&l.InlineDepth, 6)
	return l
}

// Option configures Parse.
type Option func(*config)

type config struct{ limits Limits }

// WithLimits sets the hostile-input caps of Parse; zero fields keep their
// defaults (see Limits).
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

// sanitize makes the body valid UTF-8 without control characters other than tab and newline, with \n line ends, and
// cut at Limits.Source bytes (on a line end where possible). It reports whether it cut anything.
func sanitize(md string, lim Limits) (string, bool) {
	cut := false
	if len(md) > lim.Source {
		end := lim.Source
		for end > 0 && !utf8.RuneStart(md[end]) {
			end--
		}
		md = md[:end]
		if i := strings.LastIndexByte(md, '\n'); i > len(md)/2 {
			md = md[:i]
		}
		cut = true
	}
	md = strings.ToValidUTF8(md, "�")
	md = strings.ReplaceAll(md, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			return -1
		case r == '\u2028' || r == '\u2029':
			return '\n'
		}
		return r
	}, md), cut
}
