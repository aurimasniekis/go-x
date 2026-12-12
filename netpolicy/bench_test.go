package netpolicy_test

import (
	"net/netip"
	"net/url"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// CheckAddr runs on every connection attempt.
func BenchmarkCheckAddr(b *testing.B) {
	p := netpolicy.Policy{}
	for _, s := range []string{"93.184.215.14", "10.1.2.3", "2606:4700::1111", "::ffff:127.0.0.1"} {
		addr := netip.MustParseAddr(s)
		b.Run(s, func(b *testing.B) {
			for b.Loop() {
				_ = p.CheckAddr(addr)
			}
		})
	}
}

func BenchmarkCheckURL(b *testing.B) {
	p := netpolicy.Policy{}
	u, err := url.Parse("https://idp.example.com/.well-known/openid-configuration")
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		_ = p.CheckURL(u)
	}
}
