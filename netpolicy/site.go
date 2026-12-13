package netpolicy

import (
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"unicode/utf8"
)

// SameSite reports whether a and b belong to the same site: the same
// scheme, and hosts with the same registrable domain (the public suffix
// plus one label, such as example.com or example.co.uk). Ports and paths
// are ignored. Use it to require that endpoints listed in a document, such
// as an OpenID Connect provider's token and key set URLs, are on the
// issuer's own site.
//
// psl supplies the public suffix list, for example
// golang.org/x/net/publicsuffix.List. When psl is nil, SameSite cannot
// tell where registrable domains begin and uses a stricter rule instead:
// the hosts are equal, or one is a subdomain of the other and the shorter
// one has at least two labels (example.com and auth.example.com are the
// same site; login.example.com and api.example.com are not). Under that
// rule a host that is itself a multi-label public suffix (co.uk) counts as
// a registrable domain, so pass a list when such hosts are possible.
//
// Host names are compared case-insensitively for ASCII letters only, and
// without a trailing dot. A host with any non-ASCII character is never the
// same site as anything, not even an identical host: Unicode case folding
// can turn such a name into a different host than the browser resolves, so
// write internationalized names in their ASCII (punycode, xn--) form. IP
// literals are the same site only as themselves. A nil URL, an empty host,
// or a host that is a public suffix itself (under psl) is never the same
// site as anything but an identical host.
func SameSite(a, b *url.URL, psl cookiejar.PublicSuffixList) bool {
	if a == nil || b == nil || !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	ha, okA := normalizeHost(a.Hostname())
	hb, okB := normalizeHost(b.Hostname())
	if !okA || !okB || ha == "" || hb == "" {
		return false
	}
	if ha == hb {
		return true
	}
	if isIP(ha) || isIP(hb) {
		return false
	}
	if psl == nil {
		return isSubdomain(ha, hb) || isSubdomain(hb, ha)
	}
	ra := registrable(ha, psl)
	return ra != "" && ra == registrable(hb, psl)
}

// normalizeHost lowercases h and drops a trailing dot. It reports false when
// h has a non-ASCII byte, which SameSite must refuse: strings.ToLower folds
// Unicode too (U+0130 becomes "i"), so a name that differs from the one a
// browser resolves could otherwise compare equal.
func normalizeHost(h string) (string, bool) {
	for _, r := range h {
		if r >= utf8.RuneSelf {
			return "", false
		}
	}
	return strings.TrimSuffix(strings.ToLower(h), "."), true
}

func isIP(h string) bool {
	_, err := netip.ParseAddr(h)
	return err == nil
}

// isSubdomain reports whether child is below parent, and parent has at
// least two labels.
func isSubdomain(child, parent string) bool {
	return strings.Contains(parent, ".") && strings.HasSuffix(child, "."+parent)
}

// registrable returns the public suffix of h plus one label, or "" when h
// is a public suffix itself or psl gives an answer that does not fit h.
func registrable(h string, psl cookiejar.PublicSuffixList) string {
	suffix, ok := normalizeHost(psl.PublicSuffix(h))
	if !ok || suffix == "" || suffix == h || !strings.HasSuffix(h, "."+suffix) {
		return ""
	}
	rest := strings.TrimSuffix(h, "."+suffix)
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		rest = rest[i+1:]
	}
	if rest == "" {
		return ""
	}
	return rest + "." + suffix
}
