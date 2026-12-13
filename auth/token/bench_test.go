package token_test

import (
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

func BenchmarkCheck(b *testing.B) {
	f := token.MustFormat("acme", "at")
	raw, _ := f.New(nil)
	for b.Loop() {
		_ = f.Check(raw)
	}
}

func BenchmarkAuthenticate(b *testing.B) {
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[struct{}](token.NewMemoryStore[struct{}]()))
	if err != nil {
		b.Fatal(err)
	}
	raw, _, err := m.Issue(b.Context(), token.IssueInput[struct{}]{})
	if err != nil {
		b.Fatal(err)
	}
	ip := netip.MustParseAddr("192.0.2.1")
	for b.Loop() {
		if _, err := m.Authenticate(b.Context(), raw, ip); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHMACDigests(b *testing.B) {
	h, err := token.NewHMAC("acme_at_", key(2, 2), key(1, 1))
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		_, _ = h.Digests(raw1)
	}
}
