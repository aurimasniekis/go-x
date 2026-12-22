package netpolicy

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Errors returned by this package. Callers branch on them with [errors.Is];
// they arrive wrapped with details such as the refused address.
var (
	// ErrBlockedAddress reports a destination address the policy refuses:
	// loopback, private, link-local, shared (CGNAT), unspecified, multicast,
	// reserved or otherwise not publicly routable. [Policy.CheckAddr],
	// [Policy.CheckURL] (for IP literals), the dialer of [Policy.Client] and
	// [Policy.Fetch] return it.
	ErrBlockedAddress = errors.New("netpolicy: blocked address")

	// ErrScheme reports a URL scheme the policy refuses: anything but
	// https, and http unless [Policy.AllowHTTP] allows the host.
	// [Policy.CheckURL] and [Policy.Fetch] return it.
	ErrScheme = errors.New("netpolicy: scheme not allowed")

	// ErrInvalidURL reports a URL that cannot be fetched safely: unparsable,
	// opaque, without a host, with user information, or with a bad port.
	// [Policy.CheckURL] and [Policy.Fetch] return it.
	ErrInvalidURL = errors.New("netpolicy: invalid url")

	// ErrTooLarge reports a response body longer than the limit given to
	// [Policy.Fetch].
	ErrTooLarge = errors.New("netpolicy: response too large")
)

// Policy decides which outbound HTTP requests are allowed. Use it for URLs
// an attacker may choose: OpenID Connect discovery and key sets, OAuth
// client metadata documents, webhooks, link previews.
//
// The zero Policy allows https only, to publicly routable addresses only,
// verified against the system's root certificates with TLS 1.2 or later.
// Each field relaxes one rule.
//
// A Policy is a plain value; it is safe for concurrent use as long as its
// fields, and the slices and function they refer to, are not changed
// while it is in use.
type Policy struct {
	// AllowPrivate allows destinations that are not publicly routable:
	// loopback, private (RFC 1918, IPv6 unique local), shared (CGNAT),
	// documentation, benchmarking and similar ranges. Use it in
	// development and tests, or for a service that only ever talks to an
	// internal network. Unspecified, multicast, broadcast, reserved
	// (240.0.0.0/4), link-local (169.254.0.0/16, fe80::/10) and cloud
	// metadata addresses (169.254.169.254, fd00:ec2::/32,
	// 100.100.100.200 and similar) stay blocked; only an AllowPrefixes
	// entry reaches them. To open only some internal ranges, use
	// PrivatePrefixes instead. Default: false.
	AllowPrivate bool

	// PrivatePrefixes is the scoped form of AllowPrivate: an address that
	// AllowPrivate would allow is allowed when it is inside one of these
	// ranges. Everything AllowPrivate keeps blocked (unspecified,
	// multicast, broadcast, reserved, link-local and cloud metadata
	// addresses) stays blocked whatever is listed, even with 0.0.0.0/0 and
	// ::/0. That is the difference from AllowPrefixes, which opens any
	// address it lists.
	//
	// An entry matches the address as given (without its zone) and the
	// IPv4 address it is judged by: the one inside an IPv4-mapped, NAT64
	// (64:ff9b::/96), 6to4 (2002::/16) or Teredo (2001::/32, the client
	// address) address, so 10.0.0.0/8 also allows 64:ff9b::a00:1. A prefix
	// matches only its own address family: 0.0.0.0/0 allows no IPv6 address
	// such as ::1.
	//
	// A NAT64 local-use address (64:ff9b:1::/48) is the exception: it may
	// carry IPv4 in any RFC 6052 layout, so it is allowed only when the
	// entries contain every candidate IPv4 address (see [Policy.CheckAddr]).
	// IPv6 entries, even ::/0, do not apply to it.
	//
	// It only adds to AllowPrivate: with AllowPrivate set, every private
	// address is allowed already. Default: none.
	PrivatePrefixes []netip.Prefix

	// AllowPrefixes lists address ranges that are allowed even though the
	// policy would block them: an explicit exception for one internal
	// destination, such as an identity provider at 10.0.5.20/32. An address
	// inside any of these prefixes is always allowed, even link-local and
	// cloud metadata addresses, so keep entries as narrow as possible. For
	// an exception that can never open those, use PrivatePrefixes. Default:
	// none.
	AllowPrefixes []netip.Prefix

	// AllowHTTP reports whether plain http is allowed for a host name (as
	// returned by [url.URL.Hostname]), for example "localhost" in
	// development. It does not relax the address rules. Nil allows https
	// only.
	AllowHTTP func(host string) bool

	// ExtraRoots are certificate authorities trusted in addition to the
	// system's roots, for example a private CA of an internal identity
	// provider. Default: none.
	ExtraRoots []*x509.Certificate
}

// CheckAddr reports whether p allows connecting to addr. It returns nil for
// an allowed address and an error wrapping [ErrBlockedAddress], naming the
// address and the reason, otherwise. An invalid (zero) address is blocked.
//
// IPv4-mapped IPv6 addresses (::ffff:a.b.c.d) are checked as the IPv4
// address they carry, and NAT64 (64:ff9b::/96) and 6to4 (2002::/16)
// addresses as their embedded IPv4 address. A Teredo (2001::/32) address is
// never public, and is refused like its embedded client IPv4 address when
// that is one AllowPrivate keeps blocked.
//
// A NAT64 local-use (64:ff9b:1::/48, RFC 8215) address is never public
// either, and does not say where its IPv4 address is. It is read in every
// RFC 6052 layout that fits (/48, /56, /64 and /96, skipping bits 64-71);
// the candidates are the /96 reading and each other reading whose first
// octet is neither 0 nor 240 and above. One candidate that AllowPrivate
// keeps blocked refuses the address. Zones are ignored: fe80::1%eth0
// is checked as fe80::1.
func (p Policy) CheckAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrBlockedAddress)
	}
	plain := addr.WithZone("")
	unmapped := plain.Unmap()
	if containsAny(p.AllowPrefixes, plain, unmapped) {
		return nil
	}
	c, reason := classify(unmapped)
	switch c {
	case classPublic:
		return nil
	case classPrivate:
		if p.AllowPrivate || p.inPrivatePrefixes(plain, unmapped) {
			return nil
		}
	case classNever:
	}
	return fmt.Errorf("%w: %s is %s", ErrBlockedAddress, plain, reason)
}

// inPrivatePrefixes reports whether PrivatePrefixes covers an address, given
// without its zone and also unmapped.
func (p Policy) inPrivatePrefixes(plain, unmapped netip.Addr) bool {
	// A NAT64 local-use address may mean any of its candidates, so each one
	// must be listed. An IPv6 entry says nothing about where it leads.
	if b := unmapped.As16(); unmapped.Is6() && isLocalUse(b) {
		for _, v4 := range localUseCandidates(b) {
			if !containsAny(p.PrivatePrefixes, netip.AddrFrom4(v4)) {
				return false
			}
		}
		return true
	}
	if containsAny(p.PrivatePrefixes, plain, unmapped) {
		return true
	}
	v4, ok := carried(unmapped)
	return ok && containsAny(p.PrivatePrefixes, v4)
}

// containsAny reports whether one of prefixes contains one of addrs.
func containsAny(prefixes []netip.Prefix, addrs ...netip.Addr) bool {
	for _, pfx := range prefixes {
		if slices.ContainsFunc(addrs, pfx.Contains) {
			return true
		}
	}
	return false
}

// CheckURL reports whether p allows fetching u, as far as the URL alone can
// tell. It returns an error wrapping
//
//   - [ErrInvalidURL] for a nil or opaque URL, a URL without a host, with
//     user information (https://user@host/), or with a port outside 1 to
//     65535;
//   - [ErrScheme] for a scheme other than https, or http when
//     [Policy.AllowHTTP] is nil or returns false for the host;
//   - [ErrBlockedAddress] when the host is an IP literal that
//     [Policy.CheckAddr] refuses.
//
// Host names are not resolved: the address they resolve to is checked when
// the connection is made, by the client from [Policy.Client]. Error
// messages never include the URL's path, query or user information.
func (p Policy) CheckURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: nil url", ErrInvalidURL)
	}
	if u.Opaque != "" {
		return fmt.Errorf("%w: opaque url", ErrInvalidURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: user information in url", ErrInvalidURL)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: no host", ErrInvalidURL)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return fmt.Errorf("%w: bad port", ErrInvalidURL)
		}
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if p.AllowHTTP == nil || !p.AllowHTTP(host) {
			return fmt.Errorf("%w: http not allowed for this host", ErrScheme)
		}
	default:
		return fmt.Errorf("%w: %q", ErrScheme, u.Scheme)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return p.CheckAddr(addr)
	}
	return nil
}
