package ratelimit_test

import (
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// FuzzIPKey checks that IPKey never panics, gives "" or a canonical
// address or network, and keys addresses in the same network alike.
func FuzzIPKey(f *testing.F) {
	for _, s := range []string{
		"", "192.0.2.1", "192.0.2.1:80", "2001:db8::1", "[2001:db8::1]:443",
		"fe80::1%eth0", "::ffff:192.0.2.1", "[::ffff:1.2.3.4]", "[::1", "::1]", "1.2.3.4.5",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		key := ratelimit.IPKey(s)
		if key == "" {
			return
		}
		if a, err := netip.ParseAddr(key); err == nil {
			if !a.Is4() || a.String() != key {
				t.Fatalf("IPKey(%q) = %q: only IPv4 keys are bare addresses", s, key)
			}
			if ratelimit.IPKey(key) != key {
				t.Fatalf("IPKey(%q) = %q is not stable", s, key)
			}
			return
		}
		p, err := netip.ParsePrefix(key)
		if err != nil || p.Bits() != 64 || !p.Addr().Is6() || p.Masked() != p || p.String() != key {
			t.Fatalf("IPKey(%q) = %q; want an IPv4 address or a canonical IPv6 /64", s, key)
		}
		if ratelimit.IPKey(p.Addr().String()) != key {
			t.Fatalf("IPKey(%q) = %q, but its network address keys differently", s, key)
		}
	})
}
