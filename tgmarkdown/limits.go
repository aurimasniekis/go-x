package tgmarkdown

import (
	"regexp"
	"strconv"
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
	// Indent is the number of columns of leading indentation kept outside
	// fenced code. Default 64.
	Indent int
	// Markers is the number of stacked block markers (>, -, 1.) kept at the
	// start of a line. Default 16.
	Markers int
	// Delimiters is the number of emphasis delimiters (*, _, ~) in one
	// paragraph beyond which they are escaped. Default 256.
	Delimiters int
	// Brackets is the number of link brackets ([) in one paragraph beyond
	// which brackets are escaped; goldmark is quadratic in unclosed links.
	// Default 256.
	Brackets int
	// Footnotes is the number of footnote definitions ("[^n]: text") kept;
	// later definitions are escaped and show as ordinary text. goldmark is
	// quadratic in the number of definitions. Default 256.
	Footnotes int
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

// marker is one leading block marker: a quote marker, or a list marker followed by whitespace.
const marker = `[ \t]*(?:>[ \t]?|(?:[-*+]|[0-9]{1,9}[.)])[ \t]+)`

var (
	fenceRE = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")
	// delimiterRE matches what escapeDelimiters leaves alone (an escape, a code span) or a delimiter to escape.
	delimiterRE = regexp.MustCompile("\\\\[\\s\\S]|(`+)|[*_~]")
	bracketRE   = regexp.MustCompile("\\\\[\\s\\S]|(`+)|[\\[\\]]")
	// footnoteDefRE matches the start of a footnote definition line, after any block markers.
	footnoteDefRE = regexp.MustCompile(`^(?:` + marker + `)*[ \t]{0,3}(\[)\^[^\]\s]+\]:`)
)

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

// limitNesting bounds the parser's work outside fenced code, as the web renderer does: leading indentation is capped at
// lim.Indent columns, stacked block markers at Limits.Markers per line, and a paragraph with more than
// lim.Delimiters emphasis delimiters has them escaped so they show literally. Footnote definitions beyond
// lim.Footnotes are escaped too.
func limitNesting(md string, lim Limits) string {
	markers := regexp.MustCompile(`^((?:` + marker + `){` + strconv.Itoa(lim.Markers) + `})(?:` + marker + `)+`)
	var out, block []string
	flush := func() {
		if len(block) == 0 {
			return
		}
		text := strings.Join(block, "\n")
		if strings.Count(text, "*")+strings.Count(text, "_")+strings.Count(text, "~") > lim.Delimiters {
			text = escapeChars(text, delimiterRE)
		}
		if strings.Count(text, "[") > lim.Brackets {
			text = escapeChars(text, bracketRE)
		}
		out = append(out, text)
		block = block[:0]
	}
	fence := ""
	defs := 0
	for line := range strings.SplitSeq(md, "\n") {
		f := fenceRE.FindStringSubmatch(line)
		if fence != "" {
			if len(f) > 1 && f[1][0] == fence[0] && len(f[1]) >= len(fence) && strings.TrimSpace(line) == f[1] {
				fence = ""
			}
			out = append(out, line)
			continue
		}
		if f != nil {
			flush()
			fence = f[1]
			out = append(out, line)
			continue
		}
		if strings.TrimSpace(line) == "" {
			flush()
			out = append(out, line)
			continue
		}
		ws := len(line) - len(strings.TrimLeft(line, " \t"))
		cols := 0
		for _, c := range line[:ws] {
			if c == '\t' {
				cols += 4 - cols%4
			} else {
				cols++
			}
		}
		if cols > lim.Indent {
			line = strings.Repeat(" ", lim.Indent) + line[ws:]
		}
		if m := footnoteDefRE.FindStringSubmatchIndex(line); m != nil {
			if defs++; defs > lim.Footnotes {
				line = line[:m[2]] + "\\" + line[m[2]:]
			}
		}
		block = append(block, markers.ReplaceAllString(line, "$1"))
	}
	flush()
	return strings.Join(out, "\n")
}

// escapeChars escapes the single characters re matches in a paragraph (re's other alternatives match an escape or a
// backtick run), leaving code spans and existing escapes alone.
func escapeChars(block string, re *regexp.Regexp) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(block, -1) {
		if m[0] < last {
			continue
		}
		b.WriteString(block[last:m[0]])
		tok := block[m[0]:m[1]]
		switch {
		case m[2] >= 0:
			// A backtick run opens a code span only when a run of the same length closes it.
			if end := closingRun(block[m[1]:], len(tok)); end >= 0 {
				b.WriteString(block[m[0] : m[1]+end])
				last = m[1] + end
				continue
			}
			b.WriteString(tok)
		case len(tok) == 1:
			b.WriteByte('\\')
			b.WriteString(tok)
		default:
			b.WriteString(tok)
		}
		last = m[1]
	}
	b.WriteString(block[last:])
	return b.String()
}

// closingRun returns the end offset in s of the first backtick run exactly n long, or -1.
func closingRun(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		if j-i == n {
			return j
		}
		i = j
	}
	return -1
}
