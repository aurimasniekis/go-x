package gateway

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// originWide are the response headers that would act on everything the gateway
// serves, or send the client somewhere past the rewriting, on an endpoint.
func originWide() []string {
	return []string{"Clear-Site-Data", "Refresh", "Service-Worker-Allowed", "Set-Cookie2", "Strict-Transport-Security"}
}

// touchesRewritten reports a response transform that names a header the
// endpoint's own rules look after. It is refused, so that no transform decides
// where an endpoint's client goes.
func touchesRewritten(t HeaderTransform) bool {
	return t.removes("Location") || t.removes("Content-Location") || t.removes("Refresh")
}

// gatewayNames are the names under which a client of an endpoint knows the
// gateway.
type gatewayNames struct {
	own   authority // the Host of the request; the zero value when it is not one
	named bool      // that Host states its port
	hosts []string
}

func namesOf(host string, hosts []string) gatewayNames {
	n := gatewayNames{hosts: hosts}
	if a, err := parseAuthority(host, 0); err == nil {
		n.own, n.named = a, true
	} else if a, err := parseAuthority(host, 80); err == nil {
		n.own = a
	}
	return n
}

// mayName reports a reference with an authority that names the gateway, or that
// cannot be told apart from one: the gateway cannot normalize it, while a
// client may still read it as one of the names.
func (n gatewayNames) mayName(ref *url.URL) bool {
	def := uint16(80)
	if strings.EqualFold(ref.Scheme, "https") || strings.EqualFold(ref.Scheme, "wss") {
		def = 443
	}
	a, err := parseAuthority(ref.Host, def)
	if err != nil || slices.Contains(n.hosts, a.host) {
		return true
	}
	if a.host != n.own.host {
		return false
	}
	// A Host without a port is that of either scheme.
	return n.named && a.port == n.own.port || !n.named && (a.port == 80 || a.port == 443)
}

// response rewrites the headers of an endpoint's response. sent is the URL of
// the request as it was decided, without anything Credentials added, and host
// the Host the client asked for.
func (rt *route) response(h http.Header, sent *url.URL, host string) {
	names := namesOf(host, rt.hosts)
	for _, name := range originWide() {
		h.Del(name)
	}
	for _, name := range []string{"Location", "Content-Location"} {
		values := h.Values(name)
		h.Del(name)
		for _, v := range values {
			if to, ok := rt.location(v, sent, names); ok {
				h.Add(name, to)
			}
		}
	}
	cookies := h.Values("Set-Cookie")
	h.Del("Set-Cookie")
	if !rt.Cookies {
		return
	}
	for _, v := range cookies {
		if to, ok := rt.cookie(v, sent); ok {
			h.Add("Set-Cookie", to)
		}
	}
}

// dropsTrailer reports a trailer that an endpoint's response does not pass on.
func dropsTrailer(name string) bool {
	switch key := http.CanonicalHeaderKey(name); key {
	case "Location", "Content-Location", "Set-Cookie":
		return true
	default:
		return slices.Contains(originWide(), key)
	}
}

// below returns what follows the endpoint's base in a normalized path.
func (rt *route) below(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, rt.base)
	if !ok || rest != "" && rest[0] != '/' {
		return "", false
	}
	return rest, true
}

// location maps a reference of the upstream. One that stays on the upstream,
// below its base path, becomes a path below the endpoint. Anything else is left
// as it is when it is absolute, and made absolute against the upstream when it
// is not, so that the client never resolves it against the gateway. It is false
// for a value that is not a URL, for an http URL without a host, and for one
// that names the gateway: a client that followed it would stay on the gateway's
// origin, with its identity, on another endpoint.
func (rt *route) location(value string, sent *url.URL, names gatewayNames) (string, bool) {
	ref, err := url.Parse(value)
	if err != nil {
		return "", false
	}
	if (ref.Scheme == "http" || ref.Scheme == "https") && ref.Host == "" {
		// Browsers read "http:/path" and "http:path" as relative to the page
		// they came from, which is the gateway.
		return "", false
	}
	abs := sent.ResolveReference(ref)
	outside := func() (string, bool) {
		// A relative value has the upstream's authority, not the gateway's.
		// Without a scheme of its own it gets the upstream's, and with that
		// the default port.
		if ref.Host != "" && names.mayName(abs) {
			return "", false
		}
		if ref.IsAbs() {
			return value, true
		}
		return abs.String(), true
	}
	def := uint16(80)
	if rt.scheme == "https" {
		def = 443
	}
	to, err := parseAuthority(abs.Host, def)
	if err != nil || abs.Scheme != rt.scheme || abs.Opaque != "" || to != rt.to {
		return outside()
	}
	path := abs.EscapedPath()
	if path == "" {
		path = "/"
	}
	// A path that a request could not have, such as one with an encoded dot
	// segment, could climb out of the endpoint once the client resolves it.
	t, err := parseTarget(path)
	if err != nil {
		return outside()
	}
	rest, ok := rt.below(t.path)
	if !ok {
		return outside()
	}
	out := "/" + rt.Name + rest
	if abs.ForceQuery || abs.RawQuery != "" {
		out += "?" + abs.RawQuery
	}
	if abs.Fragment != "" {
		out += "#" + abs.EscapedFragment()
	}
	return out, true
}

// cookie scopes a cookie of the upstream to the endpoint. It is false for one
// that cannot be: a cookie for another domain, or for a path outside the base.
func (rt *route) cookie(value string, sent *url.URL) (string, bool) {
	c, err := http.ParseSetCookie(value)
	if err != nil {
		return "", false
	}
	if c.Domain != "" {
		domain := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if domain != rt.to.host && !strings.HasSuffix(rt.to.host, "."+domain) {
			return "", false
		}
		c.Domain = ""
	}
	path := c.Path
	if !strings.HasPrefix(path, "/") {
		// The directory of the request, as a client would take it.
		path = sent.EscapedPath()
		path = path[:max(strings.LastIndexByte(path, '/'), 1)]
	}
	t, err := parseTarget(path)
	if err != nil {
		return "", false
	}
	rest, ok := rt.below(t.path)
	switch {
	case ok:
		c.Path = "/" + rt.Name + rest
	// A path above the base covers the whole endpoint.
	case strings.HasPrefix(rt.base+"/", strings.TrimSuffix(t.path, "/")+"/"):
		c.Path = "/" + rt.Name
	default:
		return "", false
	}
	out := c.String()
	return out, out != ""
}
