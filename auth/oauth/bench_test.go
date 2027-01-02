package oauth_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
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

// A token that replaced a refresh token is written for once, then only read.
func BenchmarkAuthenticateRotated(b *testing.B) {
	e := newEnv(b, oauth.WithRefreshRepeat(time.Hour))
	clientID, tok := e.tokens(b)
	next, oerr := e.srv.Token(b.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil)
	if oerr != nil {
		b.Fatal(oerr)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := e.srv.Authenticate(b.Context(), next.AccessToken); err != nil {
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
