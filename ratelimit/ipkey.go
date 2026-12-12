package ratelimit

import (
	"fmt"
	"net/netip"
	"strings"
)

// IPKey returns the rate-limit key for a client address: an IPv4 address
// as is, an IPv6 address as its /64 network. It is IPKeyMask(ip, 32, 64).
//
// One IPv6 host usually controls a whole /64 (and often more), so keying
// single IPv6 addresses would let a client switch addresses to escape any
// limit. Use [IPKeyMask] to key wider or narrower networks.
func IPKey(ip string) string { return IPKeyMask(ip, 32, 64) }

// IPKeyMask returns the rate-limit key for a client address: the network
// of its first v4Bits bits for IPv4, or v6Bits bits for IPv6. A full-length
// prefix (32 or 128) gives the bare address, such as "192.0.2.1"; a shorter
// one gives the network in CIDR form, such as "2001:db8:1:2::/64".
//
// ip may be an address ("192.0.2.1", "2001:db8::1"), an address with a port
// as in [net/http.Request.RemoteAddr] ("192.0.2.1:5000", "[2001:db8::1]:5000")
// or a bracketed IPv6 address. IPv4-mapped IPv6 addresses
// ("::ffff:192.0.2.1") are keyed as IPv4, and IPv6 zones are dropped.
// Anything else, including the empty string, gives "": callers that do not
// reject such input share one key for all of it.
//
// IPKeyMask does not read X-Forwarded-For or similar headers: pass the
// address of the client as established by your trusted proxy setup.
//
// IPKeyMask panics if v4Bits is outside 0 to 32 or v6Bits outside 0 to 128.
func IPKeyMask(ip string, v4Bits, v6Bits int) string {
	if v4Bits < 0 || v4Bits > 32 || v6Bits < 0 || v6Bits > 128 {
		panic(fmt.Sprintf("ratelimit: IPKeyMask: prefix lengths %d (IPv4) and %d (IPv6) out of range", v4Bits, v6Bits))
	}
	addr, ok := parseAddr(ip)
	if !ok {
		return ""
	}
	addr = addr.Unmap().WithZone("")
	bits := v6Bits
	if addr.Is4() {
		bits = v4Bits
	}
	if bits == addr.BitLen() {
		return addr.String()
	}
	p, err := addr.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.String()
}

func parseAddr(s string) (netip.Addr, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		return a, true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr(), true
	}
	if inner, ok := strings.CutPrefix(s, "["); ok {
		if inner, ok := strings.CutSuffix(inner, "]"); ok {
			if a, err := netip.ParseAddr(inner); err == nil && a.Is6() {
				return a, true
			}
		}
	}
	return netip.Addr{}, false
}
