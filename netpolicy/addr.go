package netpolicy

import "net/netip"

// class is how the policy treats an address.
type class int

const (
	// classPublic is publicly routable and always allowed.
	classPublic class = iota
	// classPrivate is not publicly routable; allowed with AllowPrivate or
	// inside a PrivatePrefixes entry.
	classPrivate
	// classNever is never a sensible unicast destination, or a link-local or
	// cloud metadata address; only an AllowPrefixes entry reaches it.
	classNever
)

// classify sorts an address (already without zone and unmapped) into a
// class and says why when it is not public.
func classify(a netip.Addr) (class, string) {
	if a.Is4() {
		return classify4(a.As4())
	}
	return classify6(a.As16())
}

func classify4(b [4]byte) (class, string) {
	switch {
	case b[0] == 0:
		return classNever, "unspecified (this network, 0.0.0.0/8)"
	case b[0] >= 224 && b[0] < 240:
		return classNever, "multicast"
	case b[0] >= 240:
		return classNever, "reserved or broadcast (240.0.0.0/4)"
	case b[0] == 169 && b[1] == 254:
		return classNever, "link-local or cloud metadata (169.254.0.0/16)"
	case b == [4]byte{100, 100, 100, 200}:
		return classNever, "cloud metadata (100.100.100.200)"
	case b == [4]byte{168, 63, 129, 16}:
		return classNever, "cloud platform service (168.63.129.16)"
	case b == [4]byte{192, 0, 0, 192}:
		return classNever, "cloud metadata (192.0.0.192)"
	case b[0] == 127:
		return classPrivate, "loopback"
	case b[0] == 10,
		b[0] == 172 && b[1]&0xf0 == 16,
		b[0] == 192 && b[1] == 168:
		return classPrivate, "private (RFC 1918)"
	case b[0] == 100 && b[1]&0xc0 == 64:
		return classPrivate, "shared address space (CGNAT, 100.64.0.0/10)"
	case b[0] == 192 && b[1] == 0 && b[2] == 0:
		return classPrivate, "IETF protocol assignment (192.0.0.0/24)"
	case b[0] == 192 && b[1] == 0 && b[2] == 2,
		b[0] == 198 && b[1] == 51 && b[2] == 100,
		b[0] == 203 && b[1] == 0 && b[2] == 113:
		return classPrivate, "documentation (TEST-NET)"
	case b[0] == 198 && b[1]&0xfe == 18:
		return classPrivate, "benchmarking (198.18.0.0/15)"
	case b[0] == 192 && b[1] == 88 && b[2] == 99:
		return classPrivate, "6to4 relay anycast (192.88.99.0/24)"
	default:
		return classPublic, ""
	}
}

func classify6(b [16]byte) (class, string) {
	switch {
	case b == [16]byte{}:
		return classNever, "unspecified"
	case b[0] == 0xff:
		return classNever, "multicast"
	case b == [16]byte{15: 1}:
		return classPrivate, "loopback"
	case b[0] == 0 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]):
		return embedded(b[12:16], "NAT64")
	case b[0] == 0 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && b[4] == 0 && b[5] == 1:
		return localUse(b)
	case allZero(b[0:12]):
		// Deprecated IPv4-compatible form: judged by the carried
		// address, and never public.
		if c, reason := embedded(b[12:16], "IPv4-compatible"); c == classNever {
			return c, reason
		}
		return classPrivate, "IPv4-compatible (::/96)"
	case b[0] == 0xfe && b[1]&0xc0 == 0x80:
		return classNever, "link-local (fe80::/10)"
	case b[0] == 0xfd && b[1] == 0 && b[2] == 0x0e && b[3] == 0xc2:
		return classNever, "cloud metadata (fd00:ec2::/32)"
	case b == [16]byte{0: 0xfd, 1: 0x20, 3: 0xce, 14: 0x02, 15: 0x54}:
		return classNever, "cloud metadata (fd20:ce::254)"
	case b == [16]byte{0: 0xfd, 3: 0xc1, 12: 0xa9, 13: 0xfe, 14: 0xa9, 15: 0xfe}:
		return classNever, "cloud metadata (fd00:c1::a9fe:a9fe)"
	case b == [16]byte{0: 0xfd, 3: 0x42, 15: 0x42}:
		return classNever, "cloud metadata (fd00:42::42)"
	case b[0] == 0xfe && b[1]&0xc0 == 0xc0:
		return classPrivate, "site-local (fec0::/10)"
	case b[0]&0xfe == 0xfc:
		return classPrivate, "unique local (fc00::/7)"
	case b[0] == 0x01 && b[1] == 0 && allZero(b[2:8]):
		return classPrivate, "discard-only (100::/64)"
	case b[0]&0xe0 != 0x20:
		return classPrivate, "not global unicast (outside 2000::/3)"
	case b[0] == 0x20 && b[1] == 0x02:
		return embedded(b[2:6], "6to4")
	case isTeredo(b):
		// Teredo is never public. The server field (b[4:8]) is not judged:
		// request traffic goes to the client address, not to the server.
		client := teredoClient(b)
		if c, reason := embedded(client[:], "Teredo"); c == classNever {
			return c, reason
		}
		return classPrivate, "Teredo (2001::/32)"
	case b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0x02 && b[4] == 0 && b[5] == 0:
		return classPrivate, "benchmarking (2001:2::/48)"
	case b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && (b[3]&0xf0 == 0x10 || b[3]&0xf0 == 0x20):
		return classPrivate, "ORCHID (2001:10::/28, 2001:20::/28)"
	case b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x0d && b[3] == 0xb8,
		b[0] == 0x3f && b[1] == 0xff && b[2]&0xf0 == 0:
		return classPrivate, "documentation"
	default:
		return classPublic, ""
	}
}

// localUse classifies the RFC 8215 local-use prefix 64:ff9b:1::/48. An
// operator may map IPv4 into it with any RFC 6052 layout that fits (/48,
// /56, /64 or /96), and the address does not say which. So it is never
// public: it is private, raised to the most restrictive class among the IPv4
// candidates at all four positions.
func localUse(b [16]byte) (class, string) {
	candidates := [][4]byte{
		{b[6], b[7], b[9], b[10]},    // /48
		{b[7], b[9], b[10], b[11]},   // /56
		{b[9], b[10], b[11], b[12]},  // /64
		{b[12], b[13], b[14], b[15]}, // /96
	}
	worst, why := classPrivate, "NAT64 local use (64:ff9b:1::/48), IPv4 position unknown"
	for i, v4 := range candidates {
		// Layouts other than /96 leave noise in the other positions, which
		// often decodes to 0.x.x.x or 240+; those are not evidence of a
		// dangerous target. Link-local, metadata and multicast still are.
		if i < len(candidates)-1 && (v4[0] == 0 || v4[0] >= 240) {
			continue
		}
		if c, reason := embedded(v4[:], "NAT64 local use"); c > worst {
			worst, why = c, reason
		}
	}
	return worst, why
}

// isTeredo reports whether b is in the Teredo prefix 2001::/32.
func isTeredo(b [16]byte) bool {
	return b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0
}

// teredoClient returns the client's IPv4 address of a Teredo address, stored
// with its bits inverted in the last 32 bits (RFC 4380, section 4).
func teredoClient(b [16]byte) [4]byte {
	return [4]byte{^b[12], ^b[13], ^b[14], ^b[15]}
}

// carried returns the IPv4 address by which a NAT64 (64:ff9b::/96), 6to4
// (2002::/16) or Teredo (2001::/32) address is judged.
func carried(a netip.Addr) (netip.Addr, bool) {
	if !a.Is6() {
		return netip.Addr{}, false
	}
	b := a.As16()
	switch {
	case b[0] == 0 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]):
		return netip.AddrFrom4([4]byte(b[12:16])), true
	case b[0] == 0x20 && b[1] == 0x02:
		return netip.AddrFrom4([4]byte(b[2:6])), true
	case isTeredo(b):
		return netip.AddrFrom4(teredoClient(b)), true
	}
	return netip.Addr{}, false
}

// embedded classifies an IPv6 address by the IPv4 address it carries.
func embedded(v4 []byte, kind string) (class, string) {
	c, reason := classify4([4]byte(v4))
	if c == classPublic {
		return c, ""
	}
	return c, kind + " of " + netip.AddrFrom4([4]byte(v4)).String() + ", " + reason
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
