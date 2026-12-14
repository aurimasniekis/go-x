package webapi_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// ssoEnv is an env with one provider, "idp", backed by an in-process IDP.
type ssoEnv struct {
	*env
	idp *oidctest.IDP
}

func newIDP(t *testing.T) *oidctest.IDP { t.Helper(); return oidctest.New(t) }

func newSSOEnv(t *testing.T, jit *oidc.JITRules) *ssoEnv {
	t.Helper()
	return newSSOEnvWith(t, newIDP(t), jit, nil)
}

func newSSOEnvWith(t *testing.T, idp *oidctest.IDP, jit *oidc.JITRules, tweak func(*env)) *ssoEnv {
	t.Helper()
	se := &ssoEnv{idp: idp}
	se.env = newEnv(t, func(e *env, o *[]webapi.Option) {
		if tweak != nil {
			tweak(e)
		}
		client := oidc.NewClient(oidc.NewMemoryStore(),
			oidc.WithRedirectURI("http://"+e.srv.Listener.Addr().String()+"/auth/sso/idp/callback"),
			oidc.WithNetPolicy(idp.NetPolicy()))
		*o = append(*o, webapi.WithOIDC(client, webapi.SSOProvider{Provider: idp.Provider("idp"), Label: "Example SSO"}))
		if jit != nil {
			*o = append(*o, webapi.WithJIT(*jit))
		}
	})
	return se
}

// flow plays the browser through the whole SSO flow from the start URL and
// returns the response of the callback.
func (se *ssoEnv) flow(c *client, start string) resp {
	se.t.Helper()
	r := c.get(start)
	if r.Status != http.StatusSeeOther {
		se.t.Fatalf("start: %d %s", r.Status, r.Raw)
	}
	cb := se.idp.Authorize(se.t.Context(), r.Header.Get("Location"))
	return c.get(cb.RequestURI())
}

func TestSSOProvidersListed(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	c := se.newClient()
	ps := c.get("/auth/me").list("providers")
	if len(ps) != 1 || fmt.Sprint(ps[0]) != "map[id:idp label:Example SSO]" {
		t.Errorf("providers: %v", ps)
	}
	c.wantStatus(c.get("/auth/sso/nope/start"), http.StatusNotFound, "not_found")
	c.wantStatus(c.get("/auth/sso/nope/callback"), http.StatusNotFound, "not_found")
}

func TestSSOUnknownIdentityIsRefusedWithoutJIT(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	c := se.newClient()
	r := se.flow(c, "/auth/sso/idp/start")
	if r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/login?sso_error=not_allowed" {
		t.Fatalf("callback: %d %q", r.Status, r.Header.Get("Location"))
	}
	if c.cookieValue("session") != "" {
		t.Error("a session was created")
	}
	if !slices.Contains(se.actions(), "login:denied") {
		t.Errorf("audit: %v", se.actions())
	}
}

func TestSSOSignInCreatesAndLinksUser(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{})
	c := se.newClient()
	r := se.flow(c, "/auth/sso/idp/start?next="+url.QueryEscape("/projects/7?tab=a"))
	if r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/projects/7?tab=a" {
		t.Fatalf("callback: %d %q %s", r.Status, r.Header.Get("Location"), r.Raw)
	}
	me := c.get("/auth/me").json()
	if me["authenticated"] != true || me["has_password"] != false || len(fmt.Sprint(me["permissions"])) < 20 {
		t.Fatalf("me after sso: %v", me)
	}
	id := userID(me)

	// The same identity signs in to the same user, with no second account.
	c2 := se.newClient()
	r = se.flow(c2, "/auth/sso/idp/start")
	if r.Header.Get("Location") != "/" {
		t.Errorf("default landing = %q", r.Header.Get("Location"))
	}
	if got := userID(c2.get("/auth/me").json()); got != id {
		t.Errorf("second sign-in is user %v, want %v", got, id)
	}

	// An identity with the same e-mail address but another subject is
	// another user: e-mail never links accounts.
	se.idp.ModifyClaims(func(c map[string]any) { c["sub"] = "someone-else" })
	c3 := se.newClient()
	se.flow(c3, "/auth/sso/idp/start")
	if got := userID(c3.get("/auth/me").json()); got == id {
		t.Error("a different subject signed in to the same user")
	}
	if !slices.Contains(se.actions(), "user.signup:success") {
		t.Errorf("audit: %v", se.actions())
	}
}

func TestSSOJITRulesApply(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{EmailDomains: []string{"corp.example"}})
	se.idp.ModifyClaims(func(c map[string]any) { c["email"] = "eve@elsewhere.example"; c["email_verified"] = true })
	c := se.newClient()
	r := se.flow(c, "/auth/sso/idp/start")
	if r.Header.Get("Location") != "/login?sso_error=not_allowed" {
		t.Fatalf("callback: %d %q", r.Status, r.Header.Get("Location"))
	}
	if _, err := se.users.UserByIdentity(t.Context(), se.idp.Issuer(), "user-1"); err == nil {
		t.Error("a user was created despite the rules")
	}
}

func TestSSONoOpenRedirect(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{})
	for _, next := range []string{
		"https://evil.example/", "//evil.example", "/\\evil.example", "/%2F%2Fevil.example", "javascript:alert(1)",
		"/ok/../../etc", "/a b", "http:evil.example", "/auth/me", "/auth/sessions", "\\evil.example", "/" + strings.Repeat("a", 3000),
	} {
		c := se.newClient()
		r := se.flow(c, "/auth/sso/idp/start?next="+url.QueryEscape(next))
		if loc := r.Header.Get("Location"); r.Status != http.StatusSeeOther || loc != "/" {
			t.Errorf("next=%q redirected to %q (status %d)", next, loc, r.Status)
		}
	}
}

func TestSSOCallbackErrors(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{})

	t.Run("tampered state", func(t *testing.T) {
		t.Parallel()
		c := se.newClient()
		r := c.get("/auth/sso/idp/start")
		cb := se.idp.Authorize(t.Context(), r.Header.Get("Location"))
		q := cb.Query()
		q.Set("state", "AAAA"+q.Get("state"))
		r = c.get("/auth/sso/idp/callback?" + q.Encode())
		if r.Header.Get("Location") != "/login?sso_error=failed" || c.cookieValue("session") != "" {
			t.Errorf("%d %q", r.Status, r.Header.Get("Location"))
		}
	})
	t.Run("callback opened in another browser", func(t *testing.T) {
		t.Parallel()
		c := se.newClient()
		r := c.get("/auth/sso/idp/start")
		cb := se.idp.Authorize(t.Context(), r.Header.Get("Location"))
		other := se.newClient() // no binding cookie
		r = other.get(cb.RequestURI())
		if r.Header.Get("Location") != "/login?sso_error=failed" || other.cookieValue("session") != "" {
			t.Errorf("%d %q", r.Status, r.Header.Get("Location"))
		}
	})
	t.Run("state is single use", func(t *testing.T) {
		t.Parallel()
		c := se.newClient()
		r := c.get("/auth/sso/idp/start")
		cb := se.idp.Authorize(t.Context(), r.Header.Get("Location"))
		c.get(cb.RequestURI())
		if r := c.get(cb.RequestURI()); r.Header.Get("Location") != "/login?sso_error=failed" {
			t.Errorf("replayed callback: %d %q", r.Status, r.Header.Get("Location"))
		}
	})
	t.Run("provider error", func(t *testing.T) {
		t.Parallel()
		c := se.newClient()
		c.get("/auth/sso/idp/start")
		r := c.get("/auth/sso/idp/callback?error=access_denied&state=x")
		if r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Location"), "/login?sso_error=") {
			t.Errorf("%d %q", r.Status, r.Header.Get("Location"))
		}
		if strings.Contains(r.Header.Get("Location"), "access_denied") {
			t.Error("the provider's error text reached the redirect")
		}
	})
	t.Run("binding cookie", func(t *testing.T) {
		t.Parallel()
		c := se.newClient()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, se.srv.URL+"/auth/sso/idp/start", http.NoBody)
		res, err := c.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		for _, ck := range res.Cookies() {
			if ck.Name == "webapi_sso_binding" {
				if !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/auth/sso/idp/callback" {
					t.Errorf("binding cookie = %+v", ck)
				}
				return
			}
		}
		t.Error("no binding cookie")
	})
}

func TestSSOSessionIsNotLimitedAndReauthenticates(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{})
	c := se.newClient()
	se.flow(c, "/auth/sso/idp/start")
	c.get("/auth/me") // an SSO redirect carries no body: the SPA learns its CSRF token here
	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusOK, "")

	se.advance(10 * 60e9) // ten minutes
	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusUnauthorized, "reauth_required")
	// An SSO-only account has no password: the provider reauthenticates it.
	c.wantStatus(c.post("/auth/reauth", map[string]string{"password": goodPassword}), http.StatusUnauthorized, string(webapi.CodeInvalidCredentials))
	r := se.flow(c, "/auth/sso/idp/start?reauth=1&next=/settings")
	if r.Header.Get("Location") != "/settings" {
		t.Fatalf("reauth callback: %d %q", r.Status, r.Header.Get("Location"))
	}
	c.get("/auth/me")
	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusOK, "")

	// Reauth start needs a session.
	anon := se.newClient()
	anon.wantStatus(anon.get("/auth/sso/idp/start?reauth=1"), http.StatusUnauthorized, "unauthenticated")
}

func TestSSOReauthMustBelongToTheSession(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{})
	alice := se.newClient()
	se.flow(alice, "/auth/sso/idp/start")
	alice.get("/auth/me")
	se.advance(10 * 60e9)

	// Start a reauth as alice, but finish it in a browser that holds
	// another user's session: refused.
	r := alice.get("/auth/sso/idp/start?reauth=1")
	cb := se.idp.Authorize(t.Context(), r.Header.Get("Location"))
	se.idp.ModifyClaims(func(c map[string]any) { c["sub"] = "bob" })
	bob := se.newClient()
	se.flow(bob, "/auth/sso/idp/start")
	// Move alice's binding cookie to bob: same browser as far as the flow knows.
	bobReq := bob.get(cb.RequestURI())
	if bobReq.Status != http.StatusSeeOther || !strings.HasPrefix(bobReq.Header.Get("Location"), "/login?sso_error=") {
		t.Errorf("cross-session reauth: %d %q", bobReq.Status, bobReq.Header.Get("Location"))
	}
	alice.wantStatus(alice.postEmpty("/app/sensitive"), http.StatusUnauthorized, "reauth_required")
}

// userID returns the user ID of a session document.
func userID(me map[string]any) any {
	u, _ := me["user"].(map[string]any)
	return u["id"]
}
