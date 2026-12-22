package oauth_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

func TestLocalhostRedirectsOffByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{"http://localhost/cb"}})
	if oerr == nil || oerr.Code != oauth.CodeInvalidRedirectURI {
		t.Fatalf("Register = %v, want invalid_redirect_uri", oerr)
	}
	// A registered IP literal does not accept localhost either.
	_, oerr = e.srv.Authorize(t.Context(), testIP, e.params(e.register(t), "http://localhost:5000/cb"))
	if oerr == nil || oerr.RedirectURL() != "" {
		t.Fatalf("Authorize = %v, want a direct error", oerr)
	}
}

func TestLocalhostRedirects(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithLocalhostRedirects())
	reg, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{
		RedirectURIs: []string{"http://localhost/cb", "http://localhost:3000/fixed?a=1", "http://127.0.0.1:4000/ip"},
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	tests := []struct {
		name     string
		redirect string
		ok       bool
	}{
		{"no port", "http://localhost/cb", true},
		{"any port", "http://localhost:51234/cb", true},
		{"registered with a port, same", "http://localhost:3000/fixed?a=1", true},
		{"registered with a port, other", "http://localhost:3001/fixed?a=1", true},
		{"registered with a port, none", "http://localhost/fixed?a=1", true},
		{"other query", "http://localhost:3000/fixed?a=2", false},
		{"other path", "http://localhost:51234/other", false},
		{"https", "https://localhost:51234/cb", false},
		{"not the IP literal", "http://127.0.0.1:51234/cb", false},
		{"IP registration does not take localhost", "http://localhost:4000/ip", false},
		{"registered IP port is ignored", "http://127.0.0.1:4001/ip", true},
		{"lookalike", "http://localhost.example.com:51234/cb", false},
		{"subdomain", "http://a.localhost:51234/cb", false},
		{"trailing dot", "http://localhost.:51234/cb", false},
		{"upper case", "http://LOCALHOST:51234/cb", false},
		{"userinfo", "http://u@localhost:51234/cb", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, oerr := e.srv.Authorize(t.Context(), testIP, e.params(reg.ClientID, tt.redirect))
			if (oerr == nil) != tt.ok {
				t.Fatalf("Authorize(%q) = %v, want ok=%v", tt.redirect, oerr, tt.ok)
			}
		})
	}

	// The code is bound to the exact URI, port included.
	q := e.approve(t, reg.ClientID, "http://localhost:51234/cb")
	code := q.Get("code")
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(reg.ClientID, code, "http://localhost:51235/cb", testVerifier), nil); oerr == nil {
		t.Fatal("exchange with another port succeeded")
	}
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(reg.ClientID, code, "http://localhost:51234/cb", testVerifier), nil); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestLocalhostRedirectsStaticClient(t *testing.T) {
	t.Parallel()
	static := oauth.StaticClient{ID: "cli", RedirectURIs: []string{"http://localhost/cb"}}
	if _, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](),
		oauth.WithIssuer(testIssuer), oauth.WithStaticClients(static)); err == nil {
		t.Fatal("static localhost redirect accepted without the option")
	}
	e := newEnv(t, oauth.WithStaticClients(static), oauth.WithLocalhostRedirects())
	if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params("cli", "http://localhost:9/cb")); oerr != nil {
		t.Fatal(oerr)
	}
}
