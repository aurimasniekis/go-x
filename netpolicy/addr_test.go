package netpolicy_test

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestPolicyCheckAddr(t *testing.T) {
	t.Parallel()

	// want: "public" (always allowed), "private" (allowed with
	// AllowPrivate) or "never" (always blocked).
	tests := []struct {
		name string
		addr string
		want string
	}{
		{"v4 public", "93.184.215.14", "public"},
		{"v4 public edge below CGNAT", "100.63.255.255", "public"},
		{"v4 public edge above CGNAT", "100.128.0.0", "public"},
		{"v4 public 172.15", "172.15.255.255", "public"},
		{"v4 public 172.32", "172.32.0.0", "public"},
		{"v4 public 198.20", "198.20.0.1", "public"},
		{"v4 unspecified", "0.0.0.0", "never"},
		{"v4 this network", "0.1.2.3", "never"},
		{"v4 multicast", "224.0.0.1", "never"},
		{"v4 multicast top", "239.255.255.255", "never"},
		{"v4 reserved", "240.0.0.1", "never"},
		{"v4 broadcast", "255.255.255.255", "never"},
		{"v4 loopback", "127.0.0.1", "private"},
		{"v4 loopback other", "127.200.0.9", "private"},
		{"v4 10/8", "10.1.2.3", "private"},
		{"v4 172.16/12 low", "172.16.0.1", "private"},
		{"v4 172.16/12 high", "172.31.255.254", "private"},
		{"v4 192.168/16", "192.168.1.1", "private"},
		{"v4 link-local metadata", "169.254.169.254", "never"},
		{"v4 link-local", "169.254.1.1", "never"},
		{"v4 link-local low edge", "169.254.0.0", "never"},
		{"v4 not link-local 169.253", "169.253.1.1", "public"},
		{"v4 Alibaba metadata", "100.100.100.200", "never"},
		{"v4 CGNAT next to Alibaba metadata", "100.100.100.201", "private"},
		{"v4 Azure platform service", "168.63.129.16", "never"},
		{"v4 Oracle metadata", "192.0.0.192", "never"},
		{"v4 IETF assignment next to Oracle", "192.0.0.193", "private"},
		{"v4 CGNAT low", "100.64.0.1", "private"},
		{"v4 CGNAT high", "100.127.255.254", "private"},
		{"v4 IETF assignments", "192.0.0.8", "private"},
		{"v4 TEST-NET-1", "192.0.2.10", "private"},
		{"v4 TEST-NET-2", "198.51.100.10", "private"},
		{"v4 TEST-NET-3", "203.0.113.10", "private"},
		{"v4 benchmarking", "198.18.0.1", "private"},
		{"v4 benchmarking high", "198.19.255.255", "private"},
		{"v4 6to4 relay", "192.88.99.1", "private"},
		{"v6 public", "2606:4700::1111", "public"},
		{"v6 public 2a00", "2a00:1450:4001::1", "public"},
		{"v6 unspecified", "::", "never"},
		{"v6 multicast", "ff02::1", "never"},
		{"v6 loopback", "::1", "private"},
		{"v6 link-local", "fe80::1", "never"},
		{"v6 link-local top", "febf::1", "never"},
		{"v6 link-local with zone", "fe80::1%eth0", "never"},
		{"v6 AWS metadata", "fd00:ec2::254", "never"},
		{"v6 AWS metadata range", "fd00:ec2:1::1", "never"},
		{"v6 unique local next to AWS metadata", "fd00:ec3::1", "private"},
		{"v6 GCP metadata", "fd20:ce::254", "never"},
		{"v6 next to GCP metadata", "fd20:ce::255", "private"},
		{"v6 OCI metadata", "fd00:c1::a9fe:a9fe", "never"},
		{"v6 next to OCI metadata", "fd00:c1::a9fe:a9ff", "private"},
		{"v6 Scaleway metadata", "fd00:42::42", "never"},
		{"v6 next to Scaleway metadata", "fd00:42::43", "private"},
		{"v6 public with zone", "2606:4700::1111%eth0", "public"},
		{"v6 site-local", "fec0::1", "private"},
		{"v6 unique local fc", "fc00::1", "private"},
		{"v6 unique local fd", "fd12:3456::1", "private"},
		{"v6 discard", "100::1", "private"},
		{"v6 outside 2000::/3", "4000::1", "private"},
		{"v6 IPv4-compatible loopback", "::127.0.0.1", "private"},
		{"v6 IPv4-compatible public", "::8.8.8.8", "private"},
		{"v6 IPv4-compatible multicast", "::224.0.0.1", "never"},
		{"v6 IPv4-compatible broadcast", "::255.255.255.255", "never"},
		{"v6 IPv4-compatible metadata", "::169.254.169.254", "never"},
		{"v6 documentation", "2001:db8::1", "private"},
		{"v6 documentation 3fff", "3fff:0fff::1", "private"},
		{"Teredo public", "2001:0:4136:e378:8000:63bf:a247:28f1", "private"},
		{"Teredo metadata", "2001:0:4136:e378:8000:63bf:5601:5601", "never"},
		{"Teredo metadata Alibaba", "2001:0:4136:e378:8000:63bf:9b9b:9b37", "never"},
		{"Teredo loopback", "2001:0:4136:e378:8000:63bf:80ff:fffe", "private"},
		{"Teredo private", "2001:0:4136:e378:8000:63bf:f5fe:fdfc", "private"},
		{"Teredo broadcast client", "2001::", "never"},
		{"Teredo metadata server, public client", "2001:0:a9fe:a9fe:0:0:a247:28f1", "private"},
		{"next to Teredo", "2001:1::1", "public"},
		{"v6 benchmarking", "2001:2::1", "private"},
		{"v6 ORCHID", "2001:10::1", "private"},
		{"v6 ORCHIDv2", "2001:20::1", "private"},
		{"v6 not ORCHID 2001:30", "2001:30::1", "public"},
		{"NAT64 local use metadata", "64:ff9b:1::a9fe:a9fe", "never"},
		{"NAT64 local use link-local", "64:ff9b:1::a9fe:1", "never"},
		{"NAT64 local use multicast", "64:ff9b:1::e000:1", "never"},
		{"NAT64 local use loopback", "64:ff9b:1::7f00:1", "private"},
		{"NAT64 local use private", "64:ff9b:1::a00:1", "private"},
		{"NAT64 local use public /96", "64:ff9b:1::5db8:d70e", "private"},
		{"NAT64 local use public high bits", "64:ff9b:1:ffff::5db8:d70e", "private"},
		{"NAT64 local use /48 private, public /96 suffix", "64:ff9b:1:a00:0:1:5db8:d70e", "private"},
		{"NAT64 local use /48 metadata", "64:ff9b:1:a9fe:a9:fe00:5db8:d70e", "never"},
		{"NAT64 local use /64 private", "64:ff9b:1:0:a:0:15d:b8d7", "private"},
		{"NAT64 local use /64 metadata", "64:ff9b:1:0:a9:fea9:fe00:0", "never"},
		{"NAT64 local use /56 metadata", "64:ff9b:1:a9:fe:0:0:0", "never"},
		{"NAT64 local use /48 link-local", "64:ff9b:1:a9fe:0:1:0:0", "never"},
		{"mapped public", "::ffff:93.184.215.14", "public"},
		{"mapped loopback", "::ffff:127.0.0.1", "private"},
		{"mapped metadata", "::ffff:169.254.169.254", "never"},
		{"mapped unspecified", "::ffff:0.0.0.0", "never"},
		{"mapped CGNAT", "::ffff:100.64.0.1", "private"},
		{"NAT64 public", "64:ff9b::93.184.215.14", "public"},
		{"NAT64 loopback", "64:ff9b::127.0.0.1", "private"},
		{"NAT64 metadata", "64:ff9b::a9fe:a9fe", "never"},
		{"6to4 metadata", "2002:a9fe:a9fe::1", "never"},
		{"6to4 public", "2002:5db8:d70e::1", "public"},
		{"6to4 private", "2002:0a00:0001::1", "private"},
		{"6to4 multicast", "2002:e000:0001::1", "never"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := netip.MustParseAddr(tc.addr)

			strict := netpolicy.Policy{}.CheckAddr(addr)
			relaxed := netpolicy.Policy{AllowPrivate: true}.CheckAddr(addr)

			wantStrict, wantRelaxed := tc.want != "public", tc.want == "never"
			if (strict != nil) != wantStrict {
				t.Errorf("zero policy: CheckAddr(%s) = %v, want blocked %v", addr, strict, wantStrict)
			}
			if (relaxed != nil) != wantRelaxed {
				t.Errorf("AllowPrivate: CheckAddr(%s) = %v, want blocked %v", addr, relaxed, wantRelaxed)
			}
			for _, err := range []error{strict, relaxed} {
				if err != nil && !errors.Is(err, netpolicy.ErrBlockedAddress) {
					t.Errorf("CheckAddr(%s) = %v, want ErrBlockedAddress", addr, err)
				}
			}
		})
	}
}

func TestPolicyCheckAddrAllowPrefixes(t *testing.T) {
	t.Parallel()

	p := netpolicy.Policy{AllowPrefixes: []netip.Prefix{
		netip.MustParsePrefix("10.0.5.20/32"),
		netip.MustParsePrefix("fd00:1::/64"),
		netip.MustParsePrefix("169.254.169.254/32"),
	}}
	tests := []struct {
		name    string
		addr    string
		blocked bool
	}{
		{"listed v4", "10.0.5.20", false},
		{"listed v4 mapped", "::ffff:10.0.5.20", false},
		{"neighbor v4", "10.0.5.21", true},
		{"listed v6", "fd00:1::abcd", false},
		{"listed v6 with zone", "fd00:1::abcd%eth0", false},
		{"other v6", "fd00:2::1", true},
		{"loopback", "127.0.0.1", true},
		{"explicitly listed metadata", "169.254.169.254", false},
		{"unlisted metadata neighbor", "169.254.169.253", true},
		{"unlisted AWS v6 metadata", "fd00:ec2::254", true},
		{"public", "93.184.215.14", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := p.CheckAddr(netip.MustParseAddr(tc.addr))
			if (err != nil) != tc.blocked {
				t.Errorf("CheckAddr(%s) = %v, want blocked %v", tc.addr, err, tc.blocked)
			}
		})
	}
}

func TestPolicyCheckAddrInvalid(t *testing.T) {
	t.Parallel()

	err := netpolicy.Policy{AllowPrivate: true}.CheckAddr(netip.Addr{})
	if !errors.Is(err, netpolicy.ErrBlockedAddress) {
		t.Fatalf("CheckAddr(zero) = %v, want ErrBlockedAddress", err)
	}
}

func TestPolicyCheckAddrMessage(t *testing.T) {
	t.Parallel()

	err := netpolicy.Policy{}.CheckAddr(netip.MustParseAddr("64:ff9b::a9fe:a9fe"))
	const want = "netpolicy: blocked address: 64:ff9b::a9fe:a9fe is NAT64 of 169.254.169.254, link-local or cloud metadata (169.254.0.0/16)"
	if err == nil || err.Error() != want {
		t.Fatalf("CheckAddr error = %v, want %q", err, want)
	}
}
