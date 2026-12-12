package ratelimit_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestIPKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in, want string
	}{
		{"ipv4", "192.0.2.1", "192.0.2.1"},
		{"ipv4 with port", "192.0.2.1:5000", "192.0.2.1"},
		{"ipv6 to /64", "2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"ipv6 same /64", "2001:db8:1:2:ffff::1", "2001:db8:1:2::/64"},
		{"ipv6 with port", "[2001:db8:1:2::9]:443", "2001:db8:1:2::/64"},
		{"bracketed ipv6", "[2001:db8::1]", "2001:db8::/64"},
		{"ipv6 zone dropped", "fe80::1%eth0", "fe80::/64"},
		{"ipv4-mapped", "::ffff:192.0.2.1", "192.0.2.1"},
		{"ipv4-mapped with port", "[::ffff:192.0.2.1]:80", "192.0.2.1"},
		{"loopback v6", "::1", "::/64"},
		{"empty", "", ""},
		{"hostname", "example.com", ""},
		{"garbage", "999.1.1.1", ""},
		{"bracketed ipv4", "[192.0.2.1]", ""},
		{"cidr", "192.0.2.0/24", ""},
		{"spaces", " 192.0.2.1", ""},
		{"forwarded list", "192.0.2.1, 198.51.100.2", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ratelimit.IPKey(tt.in); got != tt.want {
				t.Errorf("IPKey(%q) = %q; want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestIPKeyMask(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in     string
		v4, v6 int
		want   string
	}{
		{"192.0.2.77", 24, 64, "192.0.2.0/24"},
		{"192.0.2.77", 0, 64, "0.0.0.0/0"},
		{"2001:db8:1:2::1", 32, 128, "2001:db8:1:2::1"},
		{"2001:db8:1:2::1", 32, 48, "2001:db8:1::/48"},
		{"2001:db8:1:2::1", 32, 0, "::/0"},
	}
	for _, tt := range tests {
		if got := ratelimit.IPKeyMask(tt.in, tt.v4, tt.v6); got != tt.want {
			t.Errorf("IPKeyMask(%q, %d, %d) = %q; want %q", tt.in, tt.v4, tt.v6, got, tt.want)
		}
	}
}

func TestIPKeyMaskPanics(t *testing.T) {
	t.Parallel()
	for _, bits := range [][2]int{{-1, 64}, {33, 64}, {32, -1}, {32, 129}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("IPKeyMask with %v did not panic", bits)
				}
			}()
			ratelimit.IPKeyMask("192.0.2.1", bits[0], bits[1])
		}()
	}
}
