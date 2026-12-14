package webapi_test

import (
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// TestSSOEachProviderGetsItsOwnRedirectURI registers two providers on one
// client that has no default redirect URI: each flow, sign-in and link alike,
// must send its own provider's callback and finish there.
func TestSSOEachProviderGetsItsOwnRedirectURI(t *testing.T) {
	t.Parallel()
	idps := map[string]*oidctest.IDP{"one": oidctest.New(t), "two": oidctest.New(t)}
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		client := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithNetPolicy(idps["one"].NetPolicy()))
		*o = append(*o, webapi.WithOIDC(client,
			webapi.SSOProvider{Provider: idps["one"].Provider("one"), Label: "One"},
			webapi.SSOProvider{Provider: idps["two"].Provider("two"), Label: "Two"}),
			webapi.WithJIT(oidc.JITRules{}), webapi.WithSSOStartLimit(1000, 1000))
	})

	for _, id := range []string{"one", "two"} {
		idp := idps[id]
		want := e.srv.URL + "/auth/sso/" + id + "/callback"

		c := e.newClient()
		r := c.get("/auth/sso/" + id + "/start")
		if r.Status != http.StatusSeeOther {
			t.Fatalf("%s start: %d %s", id, r.Status, r.Raw)
		}
		cb := idp.Authorize(t.Context(), r.Header.Get("Location"))
		if got := idp.LastAuthRequest().Get("redirect_uri"); got != want {
			t.Errorf("%s sign-in redirect_uri = %q, want %q", id, got, want)
		}
		if res := c.get(cb.RequestURI()); res.Status != http.StatusSeeOther || res.Header.Get("Location") != "/" {
			t.Fatalf("%s callback: %d %q %s", id, res.Status, res.Header.Get("Location"), res.Raw)
		}
		if c.get("/auth/me").json()["authenticated"] != true {
			t.Errorf("%s: not signed in after the callback", id)
		}

		// The same signed-in user links the provider: same callback.
		l := c.postEmpty("/auth/sso/" + id + "/link")
		if l.Status != http.StatusOK {
			t.Fatalf("%s link start: %d %s", id, l.Status, l.Raw)
		}
		cb = idp.Authorize(t.Context(), l.str("url"))
		if got := idp.LastAuthRequest().Get("redirect_uri"); got != want {
			t.Errorf("%s link redirect_uri = %q, want %q", id, got, want)
		}
		if res := c.get(cb.RequestURI()); res.Status != http.StatusSeeOther || res.Header.Get("Location") != "/" {
			t.Errorf("%s link callback: %d %q %s", id, res.Status, res.Header.Get("Location"), res.Raw)
		}
	}
}
