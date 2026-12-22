package netpolicy_test

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, v := range s {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

// TestPolicyPrivatePrefixes checks each address at CheckAddr, CheckURL and
// dial time, with PrivatePrefixes covering everything and covering narrow
// ranges (which also list never-allowed addresses, to no effect).
func TestPolicyPrivatePrefixes(t *testing.T) {
	t.Parallel()

	wide := netpolicy.Policy{PrivatePrefixes: prefixes("0.0.0.0/0", "::/0")}
	narrow := netpolicy.Policy{PrivatePrefixes: prefixes(
		"127.0.0.1/32", "10.1.0.0/16", "100.64.0.0/10", "fd12:3456::/32",
		// Never-allowed addresses: listing them opens nothing.
		"169.254.0.0/16", "100.100.100.200/32", "192.0.0.192/32", "fe80::/10",
		"fd00:ec2::254/128", "fd20:ce::254/128", "224.0.0.0/4",
	)}

	// ok is whether the policy allows the address.
	tests := []struct {
		name     string
		addr     string
		wideOK   bool
		narrowOK bool
	}{
		{"public", "93.184.215.14", true, true},
		{"loopback", "127.0.0.1", true, true},
		{"other loopback", "127.0.0.2", true, false},
		{"loopback v6", "::1", true, false},
		{"private", "10.1.2.3", true, true},
		{"other private", "10.2.0.1", true, false},
		{"unique local", "fd12:3456::1", true, true},
		{"other unique local", "fd99::1", true, false},
		{"unique local with zone", "fd12:3456::1%eth0", true, true},
		{"CGNAT", "100.64.0.1", true, true},
		{"link-local", "169.254.1.1", false, false},
		{"link-local v6", "fe80::1", false, false},
		{"link-local v6 zoned", "fe80::1%eth0", false, false},
		{"metadata", "169.254.169.254", false, false},
		{"metadata AWS v6", "fd00:ec2::254", false, false},
		{"metadata AWS v6 zoned", "fd00:ec2::254%eth0", false, false},
		{"metadata GCP v6", "fd20:ce::254", false, false},
		{"metadata OCI v6", "fd00:c1::a9fe:a9fe", false, false},
		{"metadata Scaleway v6", "fd00:42::42", false, false},
		{"metadata Alibaba", "100.100.100.200", false, false},
		{"metadata Oracle", "192.0.0.192", false, false},
		{"multicast", "224.0.0.1", false, false},
		{"multicast v6", "ff02::1", false, false},
		{"unspecified", "0.0.0.0", false, false},
		{"unspecified v6", "::", false, false},
		{"broadcast", "255.255.255.255", false, false},
		{"reserved", "240.0.0.1", false, false},
		{"mapped private", "::ffff:10.1.2.3", true, true},
		{"mapped other private", "::ffff:10.2.0.1", true, false},
		{"mapped metadata", "::ffff:169.254.169.254", false, false},
		{"mapped metadata Alibaba", "::ffff:100.100.100.200", false, false},
		{"NAT64 private", "64:ff9b::10.1.2.3", true, true},
		{"NAT64 other private", "64:ff9b::10.2.0.1", true, false},
		{"NAT64 metadata", "64:ff9b::a9fe:a9fe", false, false},
		{"NAT64 local use private", "64:ff9b:1::a01:203", true, true},
		{"NAT64 local use metadata", "64:ff9b:1::a9fe:a9fe", false, false},
		{"6to4 private", "2002:a01:203::1", true, true},
		{"6to4 other private", "2002:a02:1::1", true, false},
		{"6to4 metadata", "2002:a9fe:a9fe::1", false, false},
		{"Teredo private", "2001:0:4136:e378:8000:63bf:f5fe:fdfc", true, true},
		{"Teredo other private", "2001:0:4136:e378:8000:63bf:f5fd:fffe", true, false},
		{"Teredo loopback", "2001:0:4136:e378:8000:63bf:80ff:fffe", true, true},
		{"Teredo public", "2001:0:4136:e378:8000:63bf:a247:28f1", true, false},
		{"Teredo metadata", "2001:0:4136:e378:8000:63bf:5601:5601", false, false},
		{"IPv4-compatible metadata", "::169.254.169.254", false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := netip.MustParseAddr(tc.addr)
			// url.URL.String escapes the zone's percent sign.
			u := &url.URL{Scheme: "https", Host: net.JoinHostPort(tc.addr, "443")}
			u, err := url.Parse(u.String())
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []struct {
				name   string
				policy netpolicy.Policy
				ok     bool
			}{{"wide", wide, tc.wideOK}, {"narrow", narrow, tc.narrowOK}} {
				dial := p.policy.DialControl()("tcp", net.JoinHostPort(tc.addr, "443"), nil)
				for check, err := range map[string]error{
					"CheckAddr":   p.policy.CheckAddr(addr),
					"CheckURL":    p.policy.CheckURL(u),
					"DialControl": dial,
				} {
					if (err == nil) != p.ok {
						t.Errorf("%s: %s(%s) = %v, want allowed %v", p.name, check, tc.addr, err, p.ok)
					}
					if err != nil && !errors.Is(err, netpolicy.ErrBlockedAddress) {
						t.Errorf("%s: %s(%s) = %v, want ErrBlockedAddress", p.name, check, tc.addr, err)
					}
				}
			}
		})
	}
}

// rfc6052 puts v4 into 64:ff9b:1::/48 in the given layout with a zero
// suffix. The positions skip byte 8, the u octet.
func rfc6052(layout int, v4 string) netip.Addr {
	at := map[int][4]int{
		48: {6, 7, 9, 10},
		56: {7, 9, 10, 11},
		64: {9, 10, 11, 12},
		96: {12, 13, 14, 15},
	}[layout]
	b := [16]byte{1: 0x64, 2: 0xff, 3: 0x9b, 5: 0x01}
	for i, octet := range netip.MustParseAddr(v4).As4() {
		b[at[i]] = octet
	}
	return netip.AddrFrom16(b)
}

// TestPolicyNAT64LocalUseLayouts encodes each IPv4 address in every layout.
// With a zero suffix, the /48 and /56 layouts read as 0.0.0.0 at /96, so
// they are never allowed; a /64 address also reads as its last octet
// followed by zeros at /96.
func TestPolicyNAT64LocalUseLayouts(t *testing.T) {
	t.Parallel()

	wide := netpolicy.Policy{PrivatePrefixes: prefixes("0.0.0.0/0", "::/0")}
	relaxed := netpolicy.Policy{AllowPrivate: true}
	tests := []struct {
		name  string
		v4    string
		never bool
	}{
		{"metadata", "169.254.169.254", true},
		{"metadata Alibaba", "100.100.100.200", true},
		{"loopback", "127.0.0.1", false},
		{"private", "10.0.0.1", false},
		{"public", "8.8.8.8", false},
	}
	for _, tc := range tests {
		for _, layout := range []int{48, 56, 64, 96} {
			t.Run(fmt.Sprintf("%s /%d", tc.name, layout), func(t *testing.T) {
				t.Parallel()
				addr := rfc6052(layout, tc.v4)
				reachable := !tc.never && layout >= 64
				own := netpolicy.Policy{PrivatePrefixes: prefixes(tc.v4 + "/32")}
				for _, p := range []struct {
					name   string
					policy netpolicy.Policy
					ok     bool
				}{
					{"zero", netpolicy.Policy{}, false},
					{"AllowPrivate", relaxed, reachable},
					{"wide", wide, reachable},
					// A /64 address has a second candidate at /96.
					{"own address", own, !tc.never && layout == 96},
				} {
					err := p.policy.CheckAddr(addr)
					if (err == nil) != p.ok {
						t.Errorf("%s: CheckAddr(%s) = %v, want allowed %v", p.name, addr, err, p.ok)
					}
					if err != nil && !errors.Is(err, netpolicy.ErrBlockedAddress) {
						t.Errorf("%s: CheckAddr(%s) = %v, want ErrBlockedAddress", p.name, addr, err)
					}
				}
			})
		}
	}
}

// TestPolicyNAT64LocalUseCandidates covers addresses that read as different
// IPv4 addresses in different layouts.
func TestPolicyNAT64LocalUseCandidates(t *testing.T) {
	t.Parallel()

	const private48 = "64:ff9b:1:a00:0:100:808:808" // /48 10.0.0.1, /96 8.8.8.8
	tests := []struct {
		name     string
		addr     string
		prefixes []netip.Prefix
		ok       bool
	}{
		{"IPv6 everything", private48, prefixes("::/0"), false},
		{"the local-use prefix", private48, prefixes("64:ff9b:1::/48"), false},
		{"the address itself", private48, prefixes(private48 + "/128"), false},
		{"only the /48 candidate", private48, prefixes("10.0.0.0/8"), false},
		{"only the /96 candidate", private48, prefixes("8.8.8.8/32"), false},
		{"every candidate", private48, prefixes("10.0.0.0/8", "8.8.8.8/32"), true},
		{"metadata at /48", "64:ff9b:1:a9fe:a9:fe00:808:808", prefixes("0.0.0.0/0", "::/0"), false},
		{"metadata at /56", "64:ff9b:1:a9:fe:a9fe:808:808", prefixes("0.0.0.0/0", "::/0"), false},
		{"metadata at /64", "64:ff9b:1:0:a9:fea9:fe08:808", prefixes("0.0.0.0/0", "::/0"), false},
		{"metadata at /96", "64:ff9b:1:808:8:800:a9fe:a9fe", prefixes("0.0.0.0/0", "::/0"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := netip.MustParseAddr(tc.addr)
			err := netpolicy.Policy{PrivatePrefixes: tc.prefixes}.CheckAddr(addr)
			if (err == nil) != tc.ok {
				t.Errorf("CheckAddr(%s) = %v, want allowed %v", addr, err, tc.ok)
			}
		})
	}
}
