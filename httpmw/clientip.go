package httpmw

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// Resolver finds the client address of a request: the TCP peer, or, when
// the peer is a trusted reverse proxy, the address that proxy reports in
// X-Forwarded-For.
//
// [Resolver.Resolve] walks the X-Forwarded-For entries from right to left,
// starting at the peer. While the current hop is in Trusted, the next entry
// to its left becomes the current hop. The first hop that is not trusted is
// the client. All X-Forwarded-For header lines count, in order, as if
// joined with commas, so a proxy that adds a line of its own cannot be
// skipped. The walk ends early at an empty or malformed entry and the last
// valid hop is the result; when every entry is trusted, the left-most one is.
// Entries are IP addresses, optionally with a port ("192.0.2.1:443",
// "[2001:db8::1]:443") or in brackets; the RFC 7239 Forwarded header is not
// read.
//
// Results are unmapped (an IPv4-mapped IPv6 address becomes IPv4) and carry
// no zone. Trusted and Cloudflare are matched against unmapped addresses, so
// list IPv4 ranges in IPv4 form.
//
// The zero Resolver trusts no proxy and returns the peer. A Resolver must
// not be changed while in use; it is otherwise safe for concurrent use.
type Resolver struct {
	// Trusted are the networks of reverse proxies whose X-Forwarded-For
	// entries are believed, such as a load balancer's subnet or
	// netip.MustParsePrefix("127.0.0.1/32") for a proxy on the same host.
	// Never list a network that untrusted clients can send from.
	Trusted []netip.Prefix

	// Cloudflare are Cloudflare's edge networks
	// (https://www.cloudflare.com/ips/). When the walk ends on an address
	// in one of them, the client is the CF-Connecting-IP header, which
	// Cloudflare sets on every request. A request with no valid
	// CF-Connecting-IP, or with more than one, keeps the edge address.
	// The ranges change from time to time: load them from configuration.
	// Empty: CF-Connecting-IP is never read.
	Cloudflare []netip.Prefix
}

// Resolve returns the client address of r, as described on [Resolver]. It
// returns the zero (invalid) netip.Addr when r.RemoteAddr is not an IP
// address, which happens only with custom listeners or hand-made requests.
func (rs Resolver) Resolve(r *http.Request) netip.Addr {
	hop, ok := parseHop(r.RemoteAddr)
	if !ok {
		return netip.Addr{}
	}
	hop = rs.walk(hop, r.Header.Values("X-Forwarded-For"))
	if len(rs.Cloudflare) > 0 && contains(rs.Cloudflare, hop) {
		if vs := r.Header.Values("Cf-Connecting-Ip"); len(vs) == 1 {
			if a, ok := parseHop(vs[0]); ok {
				return a
			}
		}
	}
	return hop
}

// walk steps left through the X-Forwarded-For entries while hop is trusted.
func (rs Resolver) walk(hop netip.Addr, lines []string) netip.Addr {
	for _, rest := range slices.Backward(lines) {
		for {
			if !contains(rs.Trusted, hop) {
				return hop
			}
			entry := rest
			last := true
			if j := strings.LastIndexByte(rest, ','); j >= 0 {
				entry, rest, last = rest[j+1:], rest[:j], false
			}
			a, ok := parseHop(entry)
			if !ok {
				return hop
			}
			hop = a
			if last {
				break
			}
		}
	}
	return hop
}

// Middleware stores the result of [Resolver.Resolve] in the request context,
// where [ClientIPFrom] finds it.
func (rs Resolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(WithClientIP(r.Context(), rs.Resolve(r))))
	})
}

type clientIPKey struct{}

// WithClientIP returns a copy of ctx that carries addr as the client
// address, for tests and for code that resolves it another way.
func WithClientIP(ctx context.Context, addr netip.Addr) context.Context {
	return context.WithValue(ctx, clientIPKey{}, addr)
}

// ClientIPFrom returns the client address stored by [Resolver.Middleware] or
// [WithClientIP], or the zero (invalid) netip.Addr when there is none.
func ClientIPFrom(ctx context.Context) netip.Addr {
	a, _ := ctx.Value(clientIPKey{}).(netip.Addr)
	return a
}

// ParsePrefixes parses networks for [Resolver] from configuration text. Each
// entry is a CIDR prefix ("10.0.0.0/8", "2001:db8::/32") or a single address
// ("192.0.2.10" becomes 192.0.2.10/32). Surrounding spaces are trimmed and
// empty entries skipped, so the result of strings.Split on a comma-separated
// setting can be passed directly. Prefixes are masked ("10.1.2.3/8" becomes
// 10.0.0.0/8) and IPv4-mapped IPv6 forms are converted to IPv4.
//
// It returns an error wrapping [ErrInvalidPrefix] that names the first entry
// that does not parse.
func ParsePrefixes(entries ...string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(entries))
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if p, err := netip.ParsePrefix(e); err == nil {
			out = append(out, unmapPrefix(p))
			continue
		}
		a, err := netip.ParseAddr(e)
		if err != nil || a.Zone() != "" {
			return nil, fmt.Errorf("%w: %q", ErrInvalidPrefix, e)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// unmapPrefix turns ::ffff:a.b.c.d/n (n >= 96) into a.b.c.d/(n-96).
func unmapPrefix(p netip.Prefix) netip.Prefix {
	const mappedBits = 96
	a := p.Addr()
	if a.Is4In6() && p.Bits() >= mappedBits {
		return netip.PrefixFrom(a.Unmap(), p.Bits()-mappedBits).Masked()
	}
	return p.Masked()
}

// parseHop parses a peer address or a forwarding entry: an IP address,
// optionally bracketed or with a port. The result is unmapped, without zone.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.Trim(s, " \t")
	a, err := netip.ParseAddr(s)
	if err != nil {
		host, _, splitErr := net.SplitHostPort(s)
		if splitErr != nil {
			host = s
			if len(host) > 2 && host[0] == '[' && host[len(host)-1] == ']' {
				host = host[1 : len(host)-1]
			} else {
				return netip.Addr{}, false
			}
		}
		if a, err = netip.ParseAddr(host); err != nil {
			return netip.Addr{}, false
		}
	}
	return a.Unmap().WithZone(""), true
}

func contains(ps []netip.Prefix, a netip.Addr) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
