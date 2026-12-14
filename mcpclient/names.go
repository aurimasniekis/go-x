package mcpclient

import (
	"strings"
)

const (
	// Separator joins a server's slug and a tool name in a namespaced name.
	Separator = "__"

	// MaxNameLength is the longest namespaced tool name model APIs accept.
	MaxNameLength = 64
)

// Namespace returns the name a model sees for an upstream tool: the server's
// slug, [Separator] and the tool's own name, for example "files__read".
// It does not validate its arguments; see [Tool.Usable] and [SplitName].
func Namespace(slug, tool string) string { return slug + Separator + tool }

// SplitName is the inverse of [Namespace]. It splits a namespaced name at
// the first [Separator] and reports false when the name has none, the slug
// is not a valid slug (a lowercase letter, then up to 30 lowercase letters,
// digits or hyphens) or the tool name has characters other than letters,
// digits, underscore and hyphen (at most 64).
func SplitName(name string) (slug, tool string, ok bool) {
	slug, tool, found := strings.Cut(name, Separator)
	if !found || !validSlug(slug) || !validToolName(tool) {
		return "", "", false
	}
	return slug, tool, true
}

func validSlug(s string) bool {
	if len(s) == 0 || len(s) > 31 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := range len(s) - 1 {
		c := s[i+1]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func validToolName(s string) bool {
	if len(s) == 0 || len(s) > MaxNameLength {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
