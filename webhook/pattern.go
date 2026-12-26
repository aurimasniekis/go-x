package webhook

import "strings"

const (
	maxNameLen  = 255
	maxPatterns = 100
)

// validType reports whether s is an event type: dot-separated parts of
// ASCII letters, digits, "_" and "-", at most 255 bytes.
func validType(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if part == "" {
			return false
		}
		for _, c := range []byte(part) {
			if !isWordByte(c) && c != '-' {
				return false
			}
		}
	}
	return true
}

func isWordByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// validPattern reports whether p is an event type, a type followed by ".*",
// or "*".
func validPattern(p string) bool {
	if p == "*" {
		return true
	}
	prefix, _ := strings.CutSuffix(p, ".*")
	return validType(prefix)
}

// matches reports whether the valid pattern p matches the valid event type t.
// "user.*" matches "user.created" and "user.email.changed", not "user".
func matches(p, t string) bool {
	if p == "*" || p == t {
		return true
	}
	prefix, wild := strings.CutSuffix(p, "*")
	return wild && strings.HasPrefix(t, prefix)
}
