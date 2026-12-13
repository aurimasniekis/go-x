package keyring_test

import (
	"testing"
)

func BenchmarkSeal(b *testing.B) {
	kr, _ := newKeyring(b)
	pt := make([]byte, 64)
	aad := []byte("users/totp_secret/user-1")
	for b.Loop() {
		_, _ = kr.Seal("field", aad, pt)
	}
}

func BenchmarkOpen(b *testing.B) {
	kr, _ := newKeyring(b)
	aad := []byte("users/totp_secret/user-1")
	sealed := seal(b, kr, "field", aad, make([]byte, 64))
	for b.Loop() {
		_, _ = kr.Open("field", aad, sealed)
	}
}

func BenchmarkMACAll(b *testing.B) {
	kr, _ := newKeyring(b)
	_, _ = kr.Rotate(b.Context(), "token")
	data := []byte("app_at_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG")
	for b.Loop() {
		_, _ = kr.MACAll("token", data)
	}
}
