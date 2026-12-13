package config

import (
	"strconv"
	"strings"
)

// EnvVar is one NAME=VALUE assignment from a .env file.
type EnvVar struct {
	Name  string
	Value string
	// Line is the 1-based line the assignment starts on.
	Line int
}

// DotenvError is a malformed .env file. It names the line and never holds
// the text of the line, which may contain a secret. It matches [ErrSyntax]
// with [errors.Is].
type DotenvError struct {
	// Line is the 1-based line of the problem.
	Line int
	// Msg says what is wrong.
	Msg string
}

// Error returns "config: .env line N: message".
func (e *DotenvError) Error() string {
	return "config: .env line " + strconv.Itoa(e.Line) + ": " + e.Msg
}

// Is reports whether target is [ErrSyntax].
func (e *DotenvError) Is(target error) bool { return target == ErrSyntax }

// ParseDotenv parses the text of a .env file. The grammar is small and has
// no variable expansion or command substitution:
//
//	# a comment line; blank lines are skipped
//	NAME=value            unquoted: surrounding spaces trimmed; a # after a
//	                      space (or at the start) begins a comment
//	export NAME=value     an "export " prefix is allowed
//	NAME='literal'        single quotes: taken as is, may span lines
//	NAME="a\nb"           double quotes: \n \r \t \" \\ and \$ escapes, other
//	                      backslashes kept; may span lines
//
// Names are letters, digits and underscores, not starting with a digit.
// After a closing quote only spaces and a comment may follow. A UTF-8 byte
// order mark is accepted, and CRLF and lone CR line endings count as LF (a
// CR inside a quoted value is written as the \r escape). A repeated name keeps its
// first position and its last value. It returns a [*DotenvError] for the
// first malformed line.
func ParseDotenv(data []byte) ([]EnvVar, error) {
	s := strings.ReplaceAll(strings.TrimPrefix(string(data), "\xef\xbb\xbf"), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n") // a lone CR ends a line too
	var out []EnvVar
	index := map[string]int{}
	line := 1
	for i := 0; i < len(s); {
		j := skipBlanks(s, i)
		switch {
		case j == len(s):
			i = j
			continue
		case s[j] == '\n':
			line++
			i = j + 1
			continue
		case s[j] == '#':
			i = lineEnd(s, j)
			continue
		}
		start := line
		end := lineEnd(s, j)
		if rest, ok := strings.CutPrefix(s[j:end], "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			j = skipBlanks(s, j+len("export"))
		}
		eq := strings.IndexByte(s[j:end], '=')
		if eq < 0 {
			return nil, &DotenvError{Line: start, Msg: "expected NAME=VALUE"}
		}
		name := strings.TrimRight(s[j:j+eq], " \t")
		if !validEnvName(name) {
			return nil, &DotenvError{Line: start, Msg: "invalid variable name (letters, digits and underscores, not starting with a digit)"}
		}
		k := skipBlanks(s, j+eq+1)
		var value string
		if k < len(s) && (s[k] == '\'' || s[k] == '"') {
			v, after, ok := unquote(s, k, &line)
			if !ok {
				return nil, &DotenvError{Line: start, Msg: "unterminated quoted value"}
			}
			t := skipBlanks(s, after)
			if t < len(s) && s[t] != '\n' && s[t] != '#' {
				return nil, &DotenvError{Line: line, Msg: "unexpected text after the closing quote"}
			}
			value, i = v, lineEnd(s, t)
		} else {
			raw := s[k:end]
			for c := range len(raw) {
				if raw[c] == '#' && (c == 0 || raw[c-1] == ' ' || raw[c-1] == '\t') {
					raw = raw[:c]
					break
				}
			}
			value, i = strings.TrimRight(raw, " \t"), end
		}
		if at, dup := index[name]; dup {
			out[at].Value = value
			continue
		}
		index[name] = len(out)
		out = append(out, EnvVar{Name: name, Value: value, Line: start})
	}
	return out, nil
}

func skipBlanks(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// lineEnd returns the index of the newline at or after i, or len(s).
func lineEnd(s string, i int) int {
	if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(s)
}

// unquote reads the quoted value starting at s[k] (a quote) and returns it
// and the index after the closing quote. It counts newlines into line.
func unquote(s string, k int, line *int) (string, int, bool) {
	q := s[k]
	var b strings.Builder
	for p := k + 1; p < len(s); p++ {
		c := s[p]
		switch {
		case c == q:
			return b.String(), p + 1, true
		case c == '\n':
			*line++
			b.WriteByte(c)
		case c == '\\' && q == '"' && p+1 < len(s):
			p++
			switch e := s[p]; e {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"', '\\', '$':
				b.WriteByte(e)
			default:
				if e == '\n' {
					*line++
				}
				b.WriteByte('\\')
				b.WriteByte(e)
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}
