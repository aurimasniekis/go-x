package document

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// InString returns where a character of the string n is written in the
// document. The character is given by its line and column in the value, both
// from 1; one past the end of a line is allowed. ok is false if that cannot be
// told for certain.
func (t *Tree) InString(n *Node, line, column int) (docLine, docColumn int, ok bool) {
	if t == nil || n == nil || n.Kind != String || line < 1 || column < 1 {
		return 0, 0, false
	}
	target, ok := runeOffset(n.Text, line, column)
	if !ok {
		return 0, 0, false
	}
	c, ok := t.start(n)
	if !ok {
		return 0, 0, false
	}
	i := 0
	// The first escape or character after c that is not space, kept while c
	// stays: a long run of spaces is passed over once, not once per space.
	var probe cursor
	probed := false
	for _, want := range n.Text {
		// Every character that is not space is matched, so its position is
		// exact. Spaces and breaks may be folded or indented: they only move
		// the cursor when an escape wrote them.
		at := c
		if want == ' ' || want == '\t' || want == '\n' {
			if n.style == doubleQuoted {
				if !probed {
					probe, probed = c, true
					probe.skipSpace(true)
				}
				if got, size, ok := probe.escape(); ok && got == want {
					at, c, probed = probe, probe, false
					c.advance(size)
				}
			}
		} else {
			c.skipSpace(n.style == doubleQuoted)
			at, probed = c, false
			if !c.match(want, n.style) {
				return 0, 0, false
			}
		}
		if i == target {
			return at.position()
		}
		i++
	}
	return c.position()
}

// start is the cursor before the first character of the string.
func (t *Tree) start(n *Node) (cursor, bool) {
	// The value of a block starts on the line after the indicator.
	if n.style == block {
		return cursor{lines: t.lines, line: n.Line}, true
	}
	c := cursor{lines: t.lines, line: n.Line - 1}
	if !c.column(n.Column) {
		return c, false
	}
	if n.style == plain {
		return c, true
	}
	quote := "'"
	if n.style == doubleQuoted {
		quote = `"`
	}
	if !strings.HasPrefix(c.rest(), quote) {
		return c, false
	}
	c.advance(1)
	return c, true
}

// runeOffset is the index of the character at line and column of s.
func runeOffset(s string, line, column int) (int, bool) {
	offset := 0
	for range line - 1 {
		head, tail, ok := strings.Cut(s, "\n")
		if !ok {
			return 0, false
		}
		offset += utf8.RuneCountInString(head) + 1
		s = tail
	}
	head, _, _ := strings.Cut(s, "\n")
	if column-1 > utf8.RuneCountInString(head) {
		return 0, false
	}
	return offset + column - 1, true
}

// cursor is a place in the lines of a document.
type cursor struct {
	lines []string
	line  int // index in lines
	at    int // byte index in the line
	chars int // characters before at
}

func (c *cursor) rest() string {
	if c.line >= len(c.lines) {
		return ""
	}
	return c.lines[c.line][c.at:]
}

// advance moves over size bytes of the line.
func (c *cursor) advance(size int) {
	c.chars += utf8.RuneCountInString(c.rest()[:size])
	c.at += size
}

// column moves to that column of the line.
func (c *cursor) column(column int) bool {
	for c.chars < column-1 {
		rest := c.rest()
		if rest == "" {
			return false
		}
		_, n := utf8.DecodeRuneInString(rest)
		c.advance(n)
	}
	return c.line < len(c.lines)
}

// skipSpace moves over white space, line breaks and, in double quotes, a
// backslash that continues a line.
func (c *cursor) skipSpace(quoted bool) {
	for c.line < len(c.lines) {
		rest := c.rest()
		switch {
		case rest == "" || quoted && rest == `\`:
			c.line, c.at, c.chars = c.line+1, 0, 0
		case rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\r':
			c.advance(1)
		default:
			return
		}
	}
}

// simpleEscape is the character a backslash and c write.
func simpleEscape(c byte) (rune, bool) {
	r, ok := map[byte]rune{
		'0': 0, 'a': 7, 'b': 8, 't': '\t', '\t': '\t', 'n': '\n', 'v': 11, 'f': 12, 'r': '\r', 'e': 27,
		' ': ' ', '"': '"', '/': '/', '\\': '\\', 'N': 0x85, '_': 0xa0, 'L': 0x2028, 'P': 0x2029,
	}[c]
	return r, ok
}

// hexRune reads the digits of an escape.
func hexRune(s string, digits int) (rune, bool) {
	if digits == 0 || len(s) < digits {
		return 0, false
	}
	v, err := strconv.ParseUint(s[:digits], 16, 32)
	if err != nil || v > utf8.MaxRune {
		return 0, false
	}
	return rune(v), true
}

// escape reads the escape of a double quoted string at the cursor.
func (c *cursor) escape() (r rune, size int, ok bool) {
	rest := c.rest()
	if len(rest) < 2 || rest[0] != '\\' {
		return 0, 0, false
	}
	if r, ok := simpleEscape(rest[1]); ok {
		return r, 2, true
	}
	digits := map[byte]int{'x': 2, 'u': 4, 'U': 8}[rest[1]]
	r, ok = hexRune(rest[2:], digits)
	if !ok {
		return 0, 0, false
	}
	size = 2 + digits
	// JSON writes a character beyond the first plane as two escapes.
	if r >= 0xd800 && r < 0xdc00 && rest[1] == 'u' && strings.HasPrefix(rest[size:], `\`+"u") {
		if low, ok := hexRune(rest[size+2:], digits); ok && low >= 0xdc00 && low < 0xe000 {
			return 0x10000 + (r-0xd800)<<10 + (low - 0xdc00), size + 2 + digits, true
		}
	}
	return r, size, true
}

// match consumes the text that wrote want.
func (c *cursor) match(want rune, s style) bool {
	rest := c.rest()
	switch {
	case s == doubleQuoted && strings.HasPrefix(rest, `\`):
		got, size, ok := c.escape()
		if !ok || got != want {
			return false
		}
		c.advance(size)
		return true
	case s == singleQuoted && want == '\'':
		if !strings.HasPrefix(rest, "''") {
			return false
		}
		c.advance(2)
		return true
	}
	got, size := utf8.DecodeRuneInString(rest)
	if size == 0 || got != want {
		return false
	}
	c.advance(size)
	return true
}

func (c *cursor) position() (line, column int, ok bool) {
	if c.line >= len(c.lines) {
		return 0, 0, false
	}
	return c.line + 1, c.chars + 1, true
}
