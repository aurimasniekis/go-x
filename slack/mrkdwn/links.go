package mrkdwn

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxURL is the longest link URL kept, in bytes; longer links become their text.
const maxURL = 2048

// allowedURL returns the URL to link to, or false when the link must be shown as text. Only absolute http and https
// URLs with a host and no user info, and mailto URLs with an address, are allowed. Characters that would end or
// divide a Slack link ("<", ">", "|"), spaces, control and other invisible characters, quotes and backticks are
// percent-encoded. A "www." link without a scheme gets http://.
func allowedURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxURL {
		return "", false
	}
	if len(raw) >= 4 && strings.EqualFold(raw[:4], "www.") {
		raw = "http://" + raw
	}
	u, err := url.Parse(encodeURL(raw))
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" || u.Hostname() == "" || u.User != nil {
			return "", false
		}
	case "mailto":
		if u.Opaque == "" || !strings.Contains(u.Opaque, "@") {
			return "", false
		}
	default:
		return "", false
	}
	// net/url keeps a query as it was, and re-escapes other parts, which can make the URL longer.
	out := encodeURL(u.String())
	if len(out) > maxURL {
		return "", false
	}
	return out, true
}

// encodeURL percent-encodes the characters that must not appear in a link target.
func encodeURL(s string) string {
	const hex = "0123456789ABCDEF"
	unsafe := func(r rune) bool {
		return r <= ' ' || r == '<' || r == '>' || r == '|' || r == '`' || r == '"' || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Z)
	}
	if !strings.ContainsFunc(s, unsafe) {
		return s
	}
	var b strings.Builder
	var buf [utf8.UTFMax]byte
	for _, r := range s {
		if !unsafe(r) {
			b.WriteRune(r)
			continue
		}
		for _, c := range buf[:utf8.EncodeRune(buf[:], r)] {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}
