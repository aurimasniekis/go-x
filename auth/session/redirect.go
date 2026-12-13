package session

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

// MaxRedirectLen is the longest target [SafeRedirect] accepts, in bytes.
const MaxRedirectLen = 2048

// SafeRedirect checks a post-sign-in redirect target taken from a
// request, such as a "next" parameter, and returns it when it is safe to
// put in a Location header. It returns ("/", false) otherwise, so the
// result can be used either way.
//
// A safe target is a path on the same site: it starts with a single "/"
// and has no scheme, host, space, control character, backslash or
// non-ASCII byte as written. Its percent-decoded path also has no
// backslash, control character or "." or ".." segment, and does not
// start with "//". Percent-encoded spaces and UTF-8 ("/a%20b",
// "/%C3%A9") are accepted. It is at most [MaxRedirectLen] bytes. Its path also
// does not start with any of the deny prefixes (compared without regard
// to letter case, on whole segments): pass the sign-in and sign-out
// paths, such as "/login" and "/logout", so a redirect cannot loop or
// sign the user out.
//
// The rules are deliberately stricter than browsers: they refuse
// everything browsers or proxies could read as another host
// ("//evil.example", "/\evil.example", "/%2F%2Fevil.example"). The test
// vectors in testdata/safe-redirect-vectors.json pin the behavior for
// other implementations, such as a web front end.
func SafeRedirect(path string, deny ...string) (string, bool) {
	if !safeRedirect(path, deny) {
		return "/", false
	}
	return path, true
}

// safeRedirect implements SafeRedirect.
func safeRedirect(target string, deny []string) bool {
	if target == "" || len(target) > MaxRedirectLen || target[0] != '/' {
		return false
	}
	for i := range len(target) {
		if c := target[i]; c <= ' ' || c >= 0x7f || c == '\\' {
			return false
		}
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return false
	}
	p := u.Path
	if p == "" || p[0] != '/' || strings.HasPrefix(p, "//") || !utf8.ValidString(p) {
		return false
	}
	for i := range len(p) {
		if c := p[i]; c < ' ' || c == 0x7f || c == '\\' {
			return false
		}
	}
	for seg := range strings.SplitSeq(p[1:], "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	for _, d := range deny {
		d = strings.TrimRight(d, "/")
		if d == "" {
			continue
		}
		if len(p) >= len(d) && strings.EqualFold(p[:len(d)], d) && (len(p) == len(d) || p[len(d)] == '/') {
			return false
		}
	}
	return true
}
