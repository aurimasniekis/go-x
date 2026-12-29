package mcpclient

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	addressStart = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://`)
	// net/http quotes a redirect's Location it cannot parse, which may be a
	// path without scheme and host, and quotes it again in the cause.
	badLocation = regexp.MustCompile(`(?s)(failed to parse Location header ).*`)
)

// scrubURLs cuts every address (scheme://...) in a log text down to its
// scheme, host and port, because user information, paths, queries and
// fragments often carry credentials: "https://example.com/…". An address
// that holds none of them, or only the path "/", is left as it is. An address
// that directly follows a quote, as in [url.Error], ends at the matching
// quote; any other ends at white space. A host with a port that is not a
// number is cut too. Text after "failed to parse Location header" is dropped.
// Paths written without a scheme are not recognized.
func scrubURLs(s string) string {
	s = badLocation.ReplaceAllString(s, "${1}…")
	var b strings.Builder
	for {
		m := addressStart.FindStringIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		end := addressEnd(s, m[0], m[1])
		b.WriteString(s[:m[1]])
		b.WriteString(scrubAddress(s[m[1]:end]))
		s = s[end:]
	}
}

// addressEnd returns where the address ends whose scheme starts at start and
// whose authority starts at from.
func addressEnd(s string, start, from int) int {
	if start > 0 && s[start-1] == '"' {
		// Quoting a quoted text again puts backslashes before the quote: the
		// closing one has as many, after any pairs that belong to the address.
		depth := backslashes(s[:start-1])
		for i := from; i < len(s); i++ {
			if s[i] == '"' && backslashes(s[:i])%(2*depth+2) == depth {
				return i - depth
			}
		}
		return len(s)
	}
	end := len(s)
	if i := strings.IndexFunc(s[from:], unicode.IsSpace); i >= 0 {
		end = from + i
	}
	// Punctuation that closes a clause stays in the text.
	return from + len(strings.TrimRight(s[from:end], `.,:;)'"`))
}

func backslashes(s string) int { return len(s) - len(strings.TrimRight(s, `\`)) }

// scrubAddress cuts what follows "scheme://" down to the host and port.
func scrubAddress(a string) string {
	authority, rest := a, ""
	if i := strings.IndexAny(a, "/?#"); i >= 0 {
		authority, rest = a[:i], a[i:]
	}
	host := authority[strings.LastIndexByte(authority, '@')+1:]
	// A port that is not a number means this is no host, perhaps a password.
	if _, port, ok := strings.Cut(host[strings.LastIndexByte(host, ']')+1:], ":"); ok && strings.Trim(port, "0123456789") != "" {
		return "…"
	}
	if host == authority && (rest == "" || rest == "/") {
		return a
	}
	return host + "/…"
}
