package mrkdwn

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// MaxSource is the number of bytes of a body that [FromMarkdown] and
	// [ToMarkdown] convert. The rest is dropped and the result ends with a line
	// holding "…".
	MaxSource = 128 << 10

	// maxIndent is the number of columns of leading indentation kept outside fenced code.
	maxIndent = 64
	// maxDelimiters is the number of emphasis delimiters in one paragraph beyond which they are escaped.
	maxDelimiters = 256
	// maxBrackets is the number of "[" in one paragraph beyond which brackets are escaped;
	// goldmark is quadratic in unclosed links.
	maxBrackets = 256
	// maxFootnotes is the number of footnote definitions kept; goldmark is quadratic in their number.
	maxFootnotes = 256
	// maxCells bounds the table cells of a body: goldmark fills every row up to the header's columns, so a short
	// source can otherwise make millions of cells.
	maxCells = 16 << 10
	// maxDepth is the nesting depth of quotes and lists that is shown; deeper content stays at this depth.
	maxDepth = 8
	// maxInlineDepth is the nesting depth of styles and links that is shown; deeper ones keep only their text.
	maxInlineDepth = 6
)

// marker is one leading block marker: a quote marker, or a list marker followed by whitespace.
const marker = `[ \t]*(?:>[ \t]?|(?:[-*+]|[0-9]{1,9}[.)])[ \t]+)`

var (
	fenceRE = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")
	// delimiterRE matches what escapeChars leaves alone (an escape, a code span) or a delimiter to escape.
	delimiterRE = regexp.MustCompile("\\\\[\\s\\S]|(`+)|[*_~]")
	bracketRE   = regexp.MustCompile("\\\\[\\s\\S]|(`+)|[\\[\\]]")
	// footnoteDefRE matches the start of a footnote definition line, after any block markers.
	footnoteDefRE = regexp.MustCompile(`^(?:` + marker + `)*[ \t]{0,3}(\[)\^[^\]\s]+\]:`)
	// markersRE matches more than 16 stacked block markers; the first 16 are kept.
	markersRE = regexp.MustCompile(`^((?:` + marker + `){16})(?:` + marker + `)+`)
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

// limitNesting bounds the Markdown parser's work outside fenced code: leading indentation is capped, stacked block
// markers are capped, a paragraph with too many emphasis delimiters or brackets has them escaped, footnote
// definitions beyond the cap are escaped and so are the pipes of a delimiter row whose table would take the body
// over maxCells cells, so that it stays ordinary text.
func limitNesting(md string) string {
	lines := strings.Split(md, "\n")
	rows := rowsAfter(lines)
	cells := 0
	out := make([]string, 0, len(lines))
	var block []string
	flush := func() {
		if len(block) == 0 {
			return
		}
		text := strings.Join(block, "\n")
		if strings.Count(text, "*")+strings.Count(text, "_")+strings.Count(text, "~") > maxDelimiters {
			text = escapeChars(text, delimiterRE)
		}
		if strings.Count(text, "[") > maxBrackets {
			text = escapeChars(text, bracketRE)
		}
		out = append(out, text)
		block = block[:0]
	}
	fence := ""
	defs := 0
	for i, line := range lines {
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
		if cols > maxIndent {
			line = strings.Repeat(" ", maxIndent) + line[ws:]
		}
		if m := footnoteDefRE.FindStringSubmatchIndex(line); m != nil {
			if defs++; defs > maxFootnotes {
				line = line[:m[2]] + "\\" + line[m[2]:]
			}
		}
		if n := tableCells(line, rows[i]); cells+n > maxCells {
			line = strings.ReplaceAll(line, "|", "\\|")
		} else {
			cells += n
		}
		block = append(block, markersRE.ReplaceAllString(line, "$1"))
	}
	flush()
	return strings.Join(out, "\n")
}

// rowsAfter returns, for every line, the number of non-blank lines from it on, which bounds the rows of a table
// that starts there.
func rowsAfter(lines []string) []int {
	rows := make([]int, len(lines))
	n := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			n = 0
		} else {
			n++
		}
		rows[i] = n
	}
	return rows
}

// tableCells returns the cells of the table that line could be the delimiter row of, with that many lines from it
// on, or 0. Tables of one or two columns without outer pipes grow only with the source and are not counted.
func tableCells(line string, rows int) int {
	if !strings.Contains(line, "-") || strings.Trim(line, " \t|:->*+.)0123456789") != "" {
		return 0
	}
	if cols := strings.Count(line, "|") + 1; cols > 3 {
		return cols * rows
	}
	return 0
}

// escapeChars escapes the single characters re matches in a paragraph (re's other alternatives match an escape or a
// backtick run), leaving code spans and existing escapes alone.
func escapeChars(block string, re *regexp.Regexp) string {
	// runs holds the offsets of the backtick runs by length, so that looking for the run that closes a code span
	// does not rescan the paragraph for every opener.
	runs := map[int][]int{}
	for i := 0; i < len(block); i++ {
		if block[i] != '`' {
			continue
		}
		j := i
		for j < len(block) && block[j] == '`' {
			j++
		}
		runs[j-i] = append(runs[j-i], i)
		i = j - 1
	}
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
			starts := runs[len(tok)]
			for len(starts) > 0 && starts[0] < m[1] {
				starts = starts[1:]
			}
			runs[len(tok)] = starts
			if len(starts) > 0 {
				last = starts[0] + len(tok)
				b.WriteString(block[m[0]:last])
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
