package token

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Default limits on how broad a source restriction may be: no broader
// than a /16 for IPv4 and a /48 for IPv6. A broader range is closer to
// "anywhere" than to a restriction, so it is more likely a mistake.
const (
	DefaultMinPrefixV4 = 16
	DefaultMinPrefixV6 = 48
)

// ParseCIDRs parses source restrictions such as "10.1.0.0/16",
// "2001:db8::/48" or a bare address ("192.0.2.7", taken as a /32 or
// /128). It rejects, with an error wrapping [ErrInvalidCIDR]:
//
//   - text that is not a prefix or address, or has a zone;
//   - a prefix with host bits set ("10.1.2.3/16"), which is usually a
//     typo; write the network address instead;
//   - an IPv4 prefix shorter than minV4 bits or an IPv6 prefix shorter
//     than minV6 bits (use [DefaultMinPrefixV4] and [DefaultMinPrefixV6]).
//
// IPv4-mapped IPv6 input ("::ffff:10.0.0.0/112") is converted to IPv4.
// The result is sorted and has no duplicates; nil input gives nil.
func ParseCIDRs(in []string, minV4, minV6 int) ([]netip.Prefix, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		var p netip.Prefix
		if strings.Contains(s, "/") {
			var err error
			if p, err = netip.ParsePrefix(s); err != nil {
				return nil, fmt.Errorf("%w: %q: %w", ErrInvalidCIDR, s, err)
			}
		} else {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("%w: %q: %w", ErrInvalidCIDR, s, err)
			}
			if a.Zone() != "" {
				return nil, fmt.Errorf("%w: %q: zones are not allowed", ErrInvalidCIDR, s)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		p = unmapPrefix(p)
		if err := checkPrefix(p, minV4, minV6); err != nil {
			return nil, fmt.Errorf("%w: %q: %w", ErrInvalidCIDR, s, err)
		}
		out = append(out, p)
	}
	return normalizePrefixes(out), nil
}

// unmapPrefix turns an IPv4-mapped IPv6 prefix of at least 96 bits into
// the IPv4 prefix it covers.
func unmapPrefix(p netip.Prefix) netip.Prefix {
	if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(a.Unmap(), p.Bits()-96)
	}
	return p
}

// checkPrefix validates one prefix against the breadth limits.
func checkPrefix(p netip.Prefix, minV4, minV6 int) error {
	switch {
	case !p.IsValid():
		return errInvalidPrefix
	case p.Masked() != p:
		return fmt.Errorf("%w: want %s", errHostBits, p.Masked())
	case p.Addr().Is4() && p.Bits() < minV4:
		return fmt.Errorf("%w /%d", errTooBroad, minV4)
	case !p.Addr().Is4() && p.Bits() < minV6:
		return fmt.Errorf("%w /%d", errTooBroad, minV6)
	}
	return nil
}

// normalizePrefixes sorts prefixes and removes duplicates.
func normalizePrefixes(ps []netip.Prefix) []netip.Prefix {
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return cmp.Compare(a.Bits(), b.Bits())
	})
	return slices.Compact(ps)
}

// coveredBy reports whether every address of p is inside one of ps.
func coveredBy(p netip.Prefix, ps []netip.Prefix) bool {
	return slices.ContainsFunc(ps, func(q netip.Prefix) bool {
		return q.Bits() <= p.Bits() && q.Contains(p.Addr())
	})
}
