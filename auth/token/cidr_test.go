package token_test

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

func TestParseCIDRs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      []string
		want    []string
		wantErr bool
	}{
		{"nil", nil, nil, false},
		{"ipv4", []string{"10.1.0.0/16"}, []string{"10.1.0.0/16"}, false},
		{"ipv6", []string{"2001:db8:1::/48"}, []string{"2001:db8:1::/48"}, false},
		{"bare ipv4", []string{"192.0.2.7"}, []string{"192.0.2.7/32"}, false},
		{"bare ipv6", []string{"2001:db8::7"}, []string{"2001:db8::7/128"}, false},
		{"spaces trimmed", []string{" 192.0.2.0/24 "}, []string{"192.0.2.0/24"}, false},
		{"mapped", []string{"::ffff:10.1.0.0/112"}, []string{"10.1.0.0/16"}, false},
		{"sorted and deduplicated", []string{"2001:db8::/64", "192.0.2.0/24", "10.0.0.0/16", "192.0.2.0/24"}, []string{"10.0.0.0/16", "192.0.2.0/24", "2001:db8::/64"}, false},
		{"ipv4 too broad", []string{"10.0.0.0/15"}, nil, true},
		{"ipv6 too broad", []string{"2001:db8::/47"}, nil, true},
		{"mapped too broad", []string{"::ffff:10.0.0.0/104"}, nil, true},
		{"host bits", []string{"10.1.2.3/16"}, nil, true},
		{"garbage", []string{"nope"}, nil, true},
		{"bad prefix", []string{"10.0.0.0/33"}, nil, true},
		{"zone", []string{"fe80::1%eth0"}, nil, true},
		{"one bad of many", []string{"10.0.0.0/16", "x"}, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := token.ParseCIDRs(c.in, token.DefaultMinPrefixV4, token.DefaultMinPrefixV6)
			if c.wantErr {
				if !errors.Is(err, token.ErrInvalidCIDR) {
					t.Fatalf("ParseCIDRs(%q) = %v, %v, want ErrInvalidCIDR", c.in, got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCIDRs(%q): %v", c.in, err)
			}
			var want []netip.Prefix
			for _, s := range c.want {
				want = append(want, netip.MustParsePrefix(s))
			}
			if !slices.Equal(got, want) {
				t.Errorf("ParseCIDRs(%q) = %v, want %v", c.in, got, want)
			}
		})
	}
}

func TestParseCIDRsLimits(t *testing.T) {
	t.Parallel()
	if _, err := token.ParseCIDRs([]string{"0.0.0.0/0", "::/0"}, 0, 0); err != nil {
		t.Errorf("limits of 0 refused /0: %v", err)
	}
	if _, err := token.ParseCIDRs([]string{"192.0.2.0/24"}, 32, 128); !errors.Is(err, token.ErrInvalidCIDR) {
		t.Errorf("a /24 under a /32 limit = %v, want ErrInvalidCIDR", err)
	}
}

func TestRecordAllowsAddr(t *testing.T) {
	t.Parallel()
	r := token.Record[struct{}]{CIDRs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/48")}}
	cases := []struct {
		addr string
		want bool
	}{
		{"192.0.2.9", true},
		{"::ffff:192.0.2.9", true},
		{"2001:db8::1", true},
		{"198.51.100.1", false},
		{"2001:db9::1", false},
		{"", false},
	}
	for _, c := range cases {
		var a netip.Addr
		if c.addr != "" {
			a = netip.MustParseAddr(c.addr)
		}
		if got := r.AllowsAddr(a); got != c.want {
			t.Errorf("AllowsAddr(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
	if !(token.Record[struct{}]{}).AllowsAddr(netip.Addr{}) {
		t.Error("a record without CIDRs refused an unknown address")
	}
}
