package oauth

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

// maxRedirectURILen bounds a redirect URI.
const maxRedirectURILen = 2048

// deniedSchemes can run code in, or leak data to, the user agent when it is
// redirected to them.
var deniedSchemes = map[string]bool{ //nolint:gochecknoglobals // constant deny-list
	"javascript": true, "data": true, "vbscript": true, "file": true,
	"about": true, "blob": true, "filesystem": true, "ftp": true,
	"mailto": true, "tel": true, "sms": true, "view-source": true,
	"chrome": true, "chrome-extension": true, "ws": true, "wss": true,
}

// redirectError builds an error wrapping ErrInvalidRedirectURI. It never
// contains the URI itself.
func redirectError(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidRedirectURI, reason)
}

// parseRedirectURI validates a redirect URI for registration and for
// authorization requests and returns it parsed. The rules:
//
//   - at most 2048 bytes of printable ASCII, no backslash;
//   - absolute, with no fragment and no user information;
//   - the scheme is not in the deny-list (javascript, data, file, ...) and has
//     at least two characters (not a Windows drive letter);
//   - http only for the loopback IP literals 127.0.0.1 and [::1] (RFC 8252
//     section 8.3 discourages "localhost", whose name can resolve elsewhere),
//     and for "localhost" when allowed, see [WithLocalhostRedirects];
//   - https with an ASCII host (internationalized names in their punycode
//     form), matched against hosts, when given, case-insensitively for ASCII
//     letters only;
//   - any other scheme is a private-use scheme for native apps: it must
//     contain a dot (reverse domain name, RFC 8252 section 7.1) and have a
//     non-empty remainder.
func parseRedirectURI(raw string, hosts []string, localhost bool) (*url.URL, error) {
	if raw == "" {
		return nil, redirectError("empty")
	}
	if len(raw) > maxRedirectURILen {
		return nil, redirectError("too long")
	}
	for i := range len(raw) {
		if b := raw[i]; b <= 0x20 || b >= 0x7f || b == '\\' {
			return nil, redirectError("contains a forbidden character")
		}
	}
	if strings.Contains(raw, "#") {
		return nil, redirectError("has a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, redirectError("not a valid URI")
	}
	if u.Scheme == "" {
		return nil, redirectError("not absolute")
	}
	if u.User != nil {
		return nil, redirectError("has user information")
	}
	scheme := strings.ToLower(u.Scheme)
	if len(scheme) < 2 || deniedSchemes[scheme] {
		return nil, redirectError("scheme not allowed")
	}
	if scheme != "http" && scheme != "https" && !strings.Contains(scheme, ".") {
		return nil, redirectError("private-use scheme must be a reverse domain name")
	}
	switch scheme {
	case "http":
		if !isLoopbackRedirect(u.Hostname(), localhost) {
			return nil, redirectError("http is only allowed for 127.0.0.1 and [::1]")
		}
	case "https":
		host := asciiLower(u.Hostname())
		if host == "" {
			return nil, redirectError("no host")
		}
		if !isASCII(host) {
			// A percent-encoded host decodes to non-ASCII text that the
			// user agent maps (IDNA) to a different name than any Unicode
			// case folding here would. Require the punycode form.
			return nil, redirectError("host must be ASCII (use the punycode form)")
		}
		if !isLoopbackIP(host) && len(hosts) > 0 && !hostAllowed(host, hosts) {
			return nil, redirectError("host not allowed")
		}
	default:
		if u.Opaque == "" && u.Host == "" && u.Path == "" {
			return nil, redirectError("empty private-use URI")
		}
	}
	return u, nil
}

// isLoopbackIP reports whether host is exactly the literal 127.0.0.1 or
// ::1: the only hosts that get plain http and the any-port rule for redirect
// URIs. Other spellings of loopback (localhost, 127.0.0.2, ::ffff:127.0.0.1)
// are not accepted, except localhost by [isLoopbackRedirect].
func isLoopbackIP(host string) bool { return host == "127.0.0.1" || host == "::1" }

// isLoopbackRedirect reports whether an http redirect URI may use host:
// a loopback IP literal, or exactly "localhost" when allowed.
func isLoopbackRedirect(host string, localhost bool) bool {
	return isLoopbackIP(host) || localhost && host == "localhost"
}

// isLoopbackHost reports whether host is localhost or a loopback address. It
// is used for the operator's own issuer and endpoint URLs, not for redirect
// URIs.
func isLoopbackHost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

// asciiLower lowercases the ASCII letters of s and leaves every other byte
// alone. Unlike [strings.ToLower] it never folds non-ASCII characters into
// ASCII ones (U+0130 into "i"), which would make two different names equal.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// isASCII reports whether s holds only ASCII bytes.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// hostAllowed matches host against exact names and "*.suffix" patterns.
func hostAllowed(host string, allowed []string) bool {
	for _, a := range allowed {
		a = asciiLower(a)
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if host == a {
			return true
		}
	}
	return false
}

// matchRedirectURI reports whether requested equals one of the registered
// URIs. The comparison is exact string equality, except that for loopback
// http URIs the port is ignored (RFC 8252 section 7.3): the scheme, host,
// path and query must still be equal. A port registered for a loopback IP
// literal must be equal too; one registered for localhost (only with the
// localhost argument) is ignored. Both sides must already be valid; an
// invalid requested URI never matches.
func matchRedirectURI(registered []string, requested string, localhost bool) bool {
	ru, err := parseRedirectURI(requested, nil, localhost)
	if err != nil {
		return false
	}
	loopback := ru.Scheme == "http" && isLoopbackRedirect(ru.Hostname(), localhost)
	for _, reg := range registered {
		if reg == requested {
			return true
		}
		if !loopback {
			continue
		}
		u, err := parseRedirectURI(reg, nil, localhost)
		if err != nil || u.Scheme != "http" || !isLoopbackRedirect(u.Hostname(), localhost) {
			continue
		}
		if u.Port() != "" && isLoopbackIP(u.Hostname()) {
			continue // a registered port is part of the identity
		}
		if u.Hostname() == ru.Hostname() && u.EscapedPath() == ru.EscapedPath() && u.RawQuery == ru.RawQuery {
			return true
		}
	}
	return false
}
