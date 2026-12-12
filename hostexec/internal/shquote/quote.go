// Package shquote quotes strings so that a POSIX shell reads them back as
// single words, unchanged.
package shquote

import "strings"

// Quote returns s quoted for a POSIX shell: a shell that parses the result
// gets exactly one word equal to s, with no expansion of any kind.
//
// Strings made only of ASCII letters, digits and "_./-" that do not start
// with '-' and are not reserved words are returned unchanged. Everything
// else, including the empty string, is wrapped in single quotes, with each
// embedded single quote closed, escaped and reopened:
//
//	Quote("it's")  // 'it'\''s'
//	Quote("")      // ''
//
// A shell cannot represent the NUL byte: the caller must reject strings
// that contain one.
func Quote(s string) string {
	if isSafe(s, false) {
		return s
	}
	return quote(s)
}

// Arg is like [Quote] for a word that is not in command position, such as
// an argument after the program name. There a leading '-' and the
// characters "=:,@%+" are plain, so they stay unquoted.
func Arg(s string) string {
	if isSafe(s, true) {
		return s
	}
	return quote(s)
}

// Join quotes words as a simple command: the first with [Quote], the rest
// with [Arg], joined with single spaces.
func Join(words []string) string {
	var b strings.Builder
	for i, w := range words {
		if i > 0 {
			b.WriteByte(' ')
			b.WriteString(Arg(w))
		} else {
			b.WriteString(Quote(w))
		}
	}
	return b.String()
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// isSafe reports whether s can be written without quotes. In command
// position '=' is not safe ("A=b" is an assignment), nor is a leading '-'
// or a reserved word. '~' is never safe: shells expand it at the start of
// a word and, in bash, after '=' too.
func isSafe(s string, arg bool) bool {
	if s == "" {
		return false
	}
	if !arg && (s[0] == '-' || isReserved(s)) {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '_', c == '.', c == '/', c == '-':
		case arg && strings.IndexByte("=:,@%+", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// isReserved reports whether s is a POSIX shell reserved word, which is
// special in command position.
func isReserved(s string) bool {
	switch s {
	case "case", "do", "done", "elif", "else", "esac", "fi", "for", "if",
		"in", "then", "until", "while":
		return true
	}
	return false
}
