package ca

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

const maxNames = 100

// validDNSName reports whether name is a lower-case or upper-case ASCII host
// name; with wildcard, the first label may be "*".
func validDNSName(name string, wildcard bool) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	if wildcard && len(labels) > 2 && labels[0] == "*" {
		labels = labels[1:]
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			c := label[i]
			switch {
			case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
			default:
				return false
			}
		}
	}
	// A numeric last label is a mistyped address, not a name, and some clients
	// read a hexadecimal one as an address too.
	last := strings.ToLower(labels[len(labels)-1])
	if hex, ok := strings.CutPrefix(last, "0x"); ok && strings.Trim(hex, "0123456789abcdef") == "" {
		return false
	}
	return strings.Trim(last, "0123456789") != ""
}

// parseIP returns the canonical form of an address without a zone.
func parseIP(s string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(s)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// normalizeHost returns one DNS name in lower case without a final dot, or
// one address in canonical form.
func normalizeHost(host string) (name string, isIP bool, err error) {
	if addr, ok := parseIP(host); ok {
		return addr.String(), true, nil
	}
	name = strings.ToLower(strings.TrimSuffix(host, "."))
	// Non-ASCII letters are refused before lower-casing can map them to ASCII.
	if !validDNSName(strings.TrimSuffix(host, "."), false) {
		return "", false, fmt.Errorf("%w: host is neither a DNS name nor an address", ErrInvalidRequest)
	}
	return name, false, nil
}

// normalizeRequest checks and canonicalizes the names of a request into new
// slices.
func normalizeRequest(r LeafRequest) (LeafRequest, error) {
	n := len(r.DNSNames) + len(r.IPs) + len(r.URIs)
	if n == 0 || n > maxNames {
		return LeafRequest{}, fmt.Errorf("%w: want 1 to %d names", ErrInvalidRequest, maxNames)
	}
	out := r
	out.DNSNames, out.IPs, out.URIs = nil, nil, nil
	for _, name := range r.DNSNames {
		trimmed := strings.TrimSuffix(name, ".")
		if !validDNSName(trimmed, true) {
			return LeafRequest{}, fmt.Errorf("%w: DNS name %q", ErrInvalidRequest, name)
		}
		out.DNSNames = append(out.DNSNames, strings.ToLower(trimmed))
	}
	for _, ip := range r.IPs {
		addr, ok := parseIP(ip)
		if !ok {
			return LeafRequest{}, fmt.Errorf("%w: address %q", ErrInvalidRequest, ip)
		}
		out.IPs = append(out.IPs, addr.String())
	}
	for _, raw := range r.URIs {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.String() != raw || !isASCII(raw) {
			return LeafRequest{}, fmt.Errorf("%w: URI", ErrInvalidRequest)
		}
		out.URIs = append(out.URIs, raw)
	}
	return out, nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}
