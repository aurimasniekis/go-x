package session

import (
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// SameOrigin reports whether r provably comes from a page of
// publicOrigin, the scheme, host and port the application is served at,
// such as "https://app.example.com".
//
// With an Origin header, the header must name publicOrigin (default
// ports and letter case do not matter). Without one, Sec-Fetch-Site
// must be "same-origin". A request with neither header, with several
// Origin headers, or with Origin "null" is not same-origin, and neither
// is any request when publicOrigin is not a valid http or https origin.
//
// With loopbackAlias, origins on loopback hosts (localhost, 127.0.0.0/8
// and ::1) with the same scheme and port count as equal, so that a
// development server configured as http://localhost:8080 accepts pages
// opened as http://127.0.0.1:8080. Leave it off in production.
func SameOrigin(r *http.Request, publicOrigin string, loopbackAlias bool) bool {
	want, ok := parseOrigin(publicOrigin, true)
	if !ok {
		return false
	}
	values := r.Header.Values("Origin")
	switch len(values) {
	case 0:
		return r.Header.Get("Sec-Fetch-Site") == "same-origin"
	case 1:
	default:
		return false
	}
	got, ok := parseOrigin(values[0], false)
	if !ok {
		return false
	}
	return got == want || loopbackAlias && got.scheme == want.scheme && got.port == want.port &&
		isLoopback(got.host) && isLoopback(want.host)
}

// origin is a parsed, normalized web origin.
type origin struct {
	scheme, host, port string
}

// parseOrigin parses an http or https origin. With trailingSlash, a
// path of "/" is allowed, as in configured origins.
func parseOrigin(s string, trailingSlash bool) (origin, bool) {
	// Browsers send origins in serialized form: printable ASCII with no
	// query, fragment, escapes or backslashes. Anything else is refused
	// before parsing, so parser leniency cannot widen what matches.
	for i := range len(s) {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("#?%\\", c) >= 0 {
			return origin{}, false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return origin{}, false
	}
	if strings.HasSuffix(u.Host, ":") || u.Path != "" && (!trailingSlash || u.Path != "/") {
		return origin{}, false
	}
	o := origin{scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Hostname()), port: u.Port()}
	if o.host == "" {
		return origin{}, false
	}
	switch o.scheme {
	case "http":
		if o.port == "" {
			o.port = "80"
		}
	case "https":
		if o.port == "" {
			o.port = "443"
		}
	default:
		return origin{}, false
	}
	return o, true
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Zone() == "" && a.Unmap().IsLoopback()
}
