package gateway

import (
	"maps"
	"net/http"
	"slices"
	"strings"
)

// HeaderTransform changes the headers of a request or of a response, as
// [Verdict.RequestHeaders] and [Verdict.ResponseHeaders] ask. The zero value
// changes nothing. Bodies are never changed.
//
// Names are matched without regard to case, and "_" stands for "-". These, and
// no others, cannot be set or removed:
//
//   - hop-by-hop: Connection, Keep-Alive, Proxy-Connection, Te, Trailer,
//     Transfer-Encoding, Upgrade, HTTP2-Settings
//   - framing and the WebSocket handshake: Content-Length, Content-Encoding,
//     Content-Range, Expect, Sec-WebSocket-*
//   - credentials: Authorization, Cookie, Cookie2, Set-Cookie, Set-Cookie2,
//     Authentication-Info, X-Api-Key, Api-Key, X-Auth-Token, Private-Token,
//     X-Goog-Api-Key, and those of [WithCredentialHeaders]
//   - proxy: Proxy-*, Forwarded, X-Forwarded-*, X-Real-Ip, X-Host, Via
//   - another host, method or path: Host, X-HTTP-Method-Override,
//     X-HTTP-Method, X-Method-Override, X-HTTP-Path-Override, X-Original-URL,
//     X-Original-URI, X-Original-Method, X-Original-Host, X-Rewrite-URL
//   - Alt-Svc
//
// A service has credential headers of its own, such as X-Vault-Token: name
// them in [WithCredentialHeaders]. A Verdict that tries, or that has a name or
// value that is not valid in HTTP, refuses the request with "transform_refused"
// before anything is sent.
//
// On a service endpoint a response transform also cannot name Location,
// Content-Location or Refresh, which the endpoint's own rules look after. The
// transforms of a response run before those rules, so nothing a transform sets
// gets past them.
//
// A transform is a fixed list of names and values: it sees nothing of the
// request or response, and it is applied to a request before Credentials
// attaches anything.
type HeaderTransform struct {
	// Set replaces every header of the name, in every spelling, by the value.
	Set map[string]string
	// Remove deletes every header of the name, in every spelling. It is
	// applied before Set.
	Remove []string
}

func (t HeaderTransform) empty() bool { return len(t.Set) == 0 && len(t.Remove) == 0 }

func (t HeaderTransform) clone() HeaderTransform {
	return HeaderTransform{Set: maps.Clone(t.Set), Remove: slices.Clone(t.Remove)}
}

// canonical is what two transforms that do the same have in common.
func (t HeaderTransform) canonical() (set map[string]string, remove []string) {
	set = make(map[string]string, len(t.Set))
	for name, value := range t.Set {
		set[headerKey(name)] = value
	}
	for _, name := range t.Remove {
		remove = append(remove, headerKey(name))
	}
	slices.Sort(remove)
	return set, slices.Compact(remove)
}

func (t HeaderTransform) equal(other HeaderTransform) bool {
	set, remove := t.canonical()
	otherSet, otherRemove := other.canonical()
	return maps.Equal(set, otherSet) && slices.Equal(remove, otherRemove)
}

// allowed reports whether every name and value of the transform may be used.
// credentials are the further credential headers of the gateway.
func (t HeaderTransform) allowed(credentials []string) bool {
	free := func(name string) bool {
		key := headerKey(name)
		return validHeaderName(name) && !fixedHeader(key) && !slices.Contains(credentials, key)
	}
	seen := make(map[string]bool, len(t.Set))
	for name, value := range t.Set {
		key := headerKey(name)
		if !free(name) || seen[key] || !validHeaderValue(value) {
			return false
		}
		seen[key] = true
	}
	return !slices.ContainsFunc(t.Remove, func(name string) bool { return !free(name) })
}

// names are the headers the transform sets or removes, without their values.
func (t HeaderTransform) names() []string {
	names := slices.Concat(slices.Collect(maps.Keys(t.Set)), t.Remove)
	for i, name := range names {
		names[i] = http.CanonicalHeaderKey(name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// removes reports whether the transform removes or replaces the header.
func (t HeaderTransform) removes(name string) bool {
	key := headerKey(name)
	for set := range t.Set {
		if headerKey(set) == key {
			return true
		}
	}
	return slices.ContainsFunc(t.Remove, func(n string) bool { return headerKey(n) == key })
}

func (t HeaderTransform) apply(h http.Header) {
	if t.empty() {
		return
	}
	for name := range h {
		if t.removes(name) {
			delete(h, name)
		}
	}
	for name, value := range t.Set {
		h.Set(name, value)
	}
}

// suppress keeps net/http from adding a header of its own, such as a sniffed
// Content-Type, in place of one the transform removed.
func (t HeaderTransform) suppress(h http.Header) {
	for _, name := range t.Remove {
		if key := http.CanonicalHeaderKey(name); len(h[key]) == 0 {
			h[key] = nil
		}
	}
}

// fixedHeader reports a header, folded by headerKey, that no transform may
// touch.
func fixedHeader(key string) bool {
	switch key {
	case "content-encoding", "content-range", "cookie2", "set-cookie", "set-cookie2",
		"authentication-info", "via", "x-real-ip", "alt-svc":
		return true
	}
	return isHopHeader(key) || isRewriteHeader(key) || isCredentialHeader(key) ||
		strings.HasPrefix(key, "proxy-") || strings.HasPrefix(key, "x-forwarded-") ||
		strings.HasPrefix(key, "sec-websocket-")
}

// validHeaderName reports a token of RFC 9110.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		switch c := name[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validHeaderValue reports a value without control characters but tabs.
func validHeaderValue(value string) bool {
	for i := range len(value) {
		if c := value[i]; c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}
