package oidc

import (
	"net/url"
	"strings"
)

const maxReturnTo = 2048

// SanitizeReturnTo returns raw when it is a local, absolute path (it
// starts with a single "/") and "/" otherwise. It refuses scheme-relative
// ("//host"), backslash ("/\host"), control-character and over-long values,
// and anything that parses with a scheme or host, so a stored return
// address cannot become an open redirect. The query string is kept.
func SanitizeReturnTo(raw string) string {
	if raw == "" || len(raw) > maxReturnTo || raw[0] != '/' {
		return "/"
	}
	if len(raw) > 1 && (raw[1] == '/' || raw[1] == '\\') {
		return "/"
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return "/"
		}
	}
	if strings.Contains(raw, "://") && strings.Index(raw, "://") < strings.IndexAny(raw+"?", "?#") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return "/"
	}
	return raw
}
