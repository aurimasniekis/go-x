package endpoint

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// ConfigSocket returns the top-level socket key of a herdr-core
// config.toml, and false when there is none. It reads just enough TOML
// for that: keys and values up to the first table, skipping every other
// value. A file it cannot read that far, a socket that is not a string,
// or a socket given twice, yields false, like hc, which ignores a config
// that does not parse.
func ConfigSocket(text []byte) (string, bool) {
	p := tomlParser{s: string(text)}
	socket, found := "", false
	for {
		p.skipBlank()
		if p.eof() || p.peek() == '[' {
			return socket, found
		}
		key, ok := p.key()
		if !ok {
			return "", false
		}
		p.skipSpace()
		if !p.take('=') {
			return "", false
		}
		p.skipSpace()
		if key == "socket" {
			if found {
				return "", false
			}
			v, ok := p.str()
			if !ok {
				return "", false
			}
			socket, found = v, true
		} else if !p.skipValue(0) {
			return "", false
		}
		p.skipSpace()
		if p.peek() == '#' {
			p.skipComment()
		}
		if !p.eof() && !p.newline() {
			return "", false
		}
	}
}

type tomlParser struct {
	s string
	i int
}

func (p *tomlParser) eof() bool { return p.i >= len(p.s) }

func (p *tomlParser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.s[p.i]
}

func (p *tomlParser) take(c byte) bool {
	if p.peek() == c && !p.eof() {
		p.i++
		return true
	}
	return false
}

func (p *tomlParser) skipSpace() {
	for !p.eof() && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *tomlParser) skipComment() {
	for !p.eof() && p.s[p.i] != '\n' {
		p.i++
	}
}

func (p *tomlParser) newline() bool {
	if strings.HasPrefix(p.s[p.i:], "\r\n") {
		p.i += 2
		return true
	}
	return p.take('\n')
}

// skipBlank skips whitespace, newlines and comments.
func (p *tomlParser) skipBlank() {
	for !p.eof() {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

func bareKeyByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// key reads a possibly dotted key and returns it with its parts joined by
// "\x00" when dotted, so only a plain socket key matches "socket".
func (p *tomlParser) key() (string, bool) {
	var parts []string
	for {
		p.skipSpace()
		var part string
		switch p.peek() {
		case '"', '\'':
			if strings.HasPrefix(p.s[p.i:], `"""`) || strings.HasPrefix(p.s[p.i:], `'''`) {
				return "", false
			}
			v, ok := p.str()
			if !ok {
				return "", false
			}
			part = v
		default:
			start := p.i
			for !p.eof() && bareKeyByte(p.s[p.i]) {
				p.i++
			}
			if p.i == start {
				return "", false
			}
			part = p.s[start:p.i]
		}
		parts = append(parts, part)
		p.skipSpace()
		if !p.take('.') {
			return strings.Join(parts, "\x00"), true
		}
	}
}

// str reads a string of any of TOML's four kinds.
func (p *tomlParser) str() (string, bool) {
	rest := p.s[p.i:]
	switch {
	case strings.HasPrefix(rest, `"""`):
		p.i += 3
		return p.basic(true)
	case strings.HasPrefix(rest, `'''`):
		p.i += 3
		return p.literal(true)
	case strings.HasPrefix(rest, `"`):
		p.i++
		return p.basic(false)
	case strings.HasPrefix(rest, `'`):
		p.i++
		return p.literal(false)
	}
	return "", false
}

// trimFirstNewline drops a newline right after a multi-line opener.
func (p *tomlParser) trimFirstNewline() {
	_ = p.newline()
}

func (p *tomlParser) literal(multi bool) (string, bool) {
	if multi {
		p.trimFirstNewline()
		end := strings.Index(p.s[p.i:], `'''`)
		if end < 0 {
			return "", false
		}
		// Up to two more quotes belong to the content.
		q := 3
		for q < 5 && p.i+end+q < len(p.s) && p.s[p.i+end+q] == '\'' {
			q++
		}
		v := p.s[p.i : p.i+end+q-3]
		p.i += end + q
		return v, validText(v, true)
	}
	end := strings.IndexAny(p.s[p.i:], "'\n")
	if end < 0 || p.s[p.i+end] != '\'' {
		return "", false
	}
	v := p.s[p.i : p.i+end]
	p.i += end + 1
	return v, validText(v, false)
}

// validText rejects control characters TOML forbids in strings.
func validText(v string, multi bool) bool {
	for _, r := range v {
		switch {
		case r == '\t':
		case multi && (r == '\n' || r == '\r'):
		case r < 0x20 || r == 0x7f:
			return false
		case r == utf8.RuneError:
			return false
		}
	}
	return true
}

func (p *tomlParser) basic(multi bool) (string, bool) {
	if multi {
		p.trimFirstNewline()
	}
	var b strings.Builder
	for !p.eof() {
		c := p.s[p.i]
		switch {
		case multi && strings.HasPrefix(p.s[p.i:], `"""`):
			// Up to two more quotes belong to the content.
			n := 3
			for n < 5 && p.i+n < len(p.s) && p.s[p.i+n] == '"' {
				n++
			}
			b.WriteString(strings.Repeat(`"`, n-3))
			p.i += n
			return b.String(), true
		case !multi && c == '"':
			p.i++
			return b.String(), true
		case c == '\\':
			if !p.escape(&b, multi) {
				return "", false
			}
		case c == '\n' || c == '\r':
			if !multi {
				return "", false
			}
			b.WriteByte(c)
			p.i++
		case c < 0x20 && c != '\t' || c == 0x7f:
			return "", false
		default:
			r, size := utf8.DecodeRuneInString(p.s[p.i:])
			if r == utf8.RuneError && size <= 1 {
				return "", false
			}
			b.WriteString(p.s[p.i : p.i+size])
			p.i += size
		}
	}
	return "", false
}

func (p *tomlParser) escape(b *strings.Builder, multi bool) bool {
	p.i++ // the backslash
	if p.eof() {
		return false
	}
	c := p.s[p.i]
	p.i++
	switch c {
	case 'b':
		b.WriteByte('\b')
	case 't':
		b.WriteByte('\t')
	case 'n':
		b.WriteByte('\n')
	case 'f':
		b.WriteByte('\f')
	case 'r':
		b.WriteByte('\r')
	case 'e':
		b.WriteByte(0x1b)
	case '"':
		b.WriteByte('"')
	case '\\':
		b.WriteByte('\\')
	case 'u', 'U', 'x':
		n := map[byte]int{'u': 4, 'U': 8, 'x': 2}[c]
		if p.i+n > len(p.s) {
			return false
		}
		code, err := strconv.ParseUint(p.s[p.i:p.i+n], 16, 32)
		if err != nil || !utf8.ValidRune(rune(code)) {
			return false
		}
		b.WriteRune(rune(code))
		p.i += n
	case ' ', '\t', '\n', '\r':
		// A line-ending backslash trims the newline and following blanks.
		if !multi {
			return false
		}
		p.i--
		p.skipSpace()
		if !p.newline() {
			return false
		}
		for !p.eof() && strings.IndexByte(" \t\r\n", p.s[p.i]) >= 0 {
			p.i++
		}
	default:
		return false
	}
	return true
}

// skipValue skips any TOML value: strings, arrays, inline tables, and
// scalars (numbers, booleans, dates), which run to the end of the line,
// a comment, or a closing delimiter inside an array or table.
func (p *tomlParser) skipValue(depth int) bool {
	if depth > 64 {
		return false
	}
	switch p.peek() {
	case '"', '\'':
		_, ok := p.str()
		return ok
	case '[':
		p.i++
		for {
			p.skipBlank()
			if p.take(']') {
				return true
			}
			if !p.skipValue(depth + 1) {
				return false
			}
			p.skipBlank()
			if p.take(']') {
				return true
			}
			if !p.take(',') {
				return false
			}
		}
	case '{':
		p.i++
		p.skipSpace()
		if p.take('}') {
			return true
		}
		for {
			if _, ok := p.key(); !ok {
				return false
			}
			p.skipSpace()
			if !p.take('=') {
				return false
			}
			p.skipSpace()
			if !p.skipValue(depth + 1) {
				return false
			}
			p.skipSpace()
			if p.take('}') {
				return true
			}
			if !p.take(',') {
				return false
			}
			p.skipSpace()
		}
	}
	start := p.i
	for !p.eof() && strings.IndexByte(",]}#\n\r", p.s[p.i]) < 0 {
		p.i++
	}
	v := strings.TrimRight(p.s[start:p.i], " \t")
	p.i = start + len(v)
	return scalar(v)
}

// scalar reports whether v can be a TOML number, boolean or date: no
// blanks, except the one a date-time may use between date and time.
func scalar(v string) bool {
	if v == "" {
		return false
	}
	date, clock, spaced := strings.Cut(v, " ")
	if !spaced {
		return !strings.ContainsAny(v, " \t")
	}
	return len(date) == 10 && date[4] == '-' && date[7] == '-' && clock != "" &&
		clock[0] >= '0' && clock[0] <= '9' && !strings.ContainsAny(clock, " \t")
}
