package netpolicy_test

import (
	"errors"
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
		{"NAT64 local use private", "64:ff9b:1::a01:203", true, false},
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
