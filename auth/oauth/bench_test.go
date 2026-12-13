package oauth_test

import (
	"testing"
)

func BenchmarkAuthenticate(b *testing.B) {
	e := newEnv(b)
	_, tok := e.tokens(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := e.srv.Authenticate(b.Context(), tok.AccessToken); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAuthorizeFlow(b *testing.B) {
	e := newEnv(b)
	clientID := e.register(b)
	b.ReportAllocs()
	for b.Loop() {
		e.approve(b, clientID, testRedirect)
	}
}
