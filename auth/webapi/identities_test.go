package webapi_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// linkFlow runs the link flow for a signed-in client and returns the callback.
func (se *ssoEnv) linkFlow(c *client, query string) resp {
	se.t.Helper()
	se.t.Helper()
	r := c.postEmpty("/auth/sso/idp/link" + query)
	if r.Status != http.StatusOK {
		se.t.Fatalf("link start: %d %s", r.Status, r.Raw)
	}
	cb := se.idp.Authorize(se.t.Context(), r.str("url"))
	return c.get(cb.RequestURI())
}

func (se *ssoEnv) identityIDs(c *client) []string {
	se.t.Helper()
	var ids []string
	for _, i := range c.get("/auth/identities").list("identities") {
		ids = append(ids, i.(map[string]any)["id"].(string)) //nolint:errcheck // a test: a wrong shape panics and fails it
	}
	return ids
}

func TestLinkThenSignInWithSSO(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil) // no JIT: only a linked identity can sign in
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	if n := c.get("/auth/me").json()["identities"]; n != float64(0) {
		t.Fatalf("identities before linking = %v", n)
	}

	r := se.linkFlow(c, "?next="+url.QueryEscape("/settings?tab=sso"))
	if r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/settings?tab=sso" {
		t.Fatalf("link callback: %d %q %s", r.Status, r.Header.Get("Location"), r.Raw)
	}
	if n := c.get("/auth/me").json()["identities"]; n != float64(1) {
		t.Errorf("identities after linking = %v", n)
	}
	list := c.get("/auth/identities").list("identities")
	if len(list) != 1 {
		t.Fatalf("identities: %v", list)
	}
	got := list[0].(map[string]any) //nolint:errcheck // a test: a wrong shape panics and fails it
	if got["provider"] != "idp" || got["label"] != "Example SSO" || got["issuer"] != se.idp.Issuer() || got["linked_at"] == "" {
		t.Errorf("identity document: %v", got)
	}
	if _, leaks := got["subject"]; leaks {
		t.Error("the document exposes the subject")
	}

	// Linking again is idempotent.
	se.linkFlow(c, "")
	if ids := se.identityIDs(c); len(ids) != 1 {
		t.Errorf("identities after relinking: %v", ids)
	}

	// The provider now signs in to the same account, with no new user.
	c2 := se.newClient()
	r = se.flow(c2, "/auth/sso/idp/start")
	if r.Header.Get("Location") != "/" {
		t.Fatalf("sign-in: %d %q", r.Status, r.Header.Get("Location"))
	}
	me := c2.get("/auth/me").json()
	if userID(me) != "id-alice" || me["has_password"] != true {
		t.Errorf("signed in as %v", me)
	}
	for _, want := range []string{"identity.link:success", "login:success"} {
		if !slices.Contains(se.actions(), want) {
			t.Errorf("audit lacks %s: %v", want, se.actions())
		}
	}
}

func TestLinkIdentityOwnedByAnotherUserFails(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	se.addUser("bob", "member")
	if err := se.users.LinkIdentity(t.Context(), "id-bob", se.idp.Issuer(), "user-1"); err != nil {
		t.Fatal(err)
	}
	alice := se.newClient()
	alice.login("alice")
	r := se.linkFlow(alice, "")
	if r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/login?sso_error=linked_elsewhere" {
		t.Fatalf("callback: %d %q", r.Status, r.Header.Get("Location"))
	}
	if ids := se.identityIDs(alice); len(ids) != 0 {
		t.Errorf("alice got identities %v", ids)
	}
	if u, err := se.users.UserByIdentity(t.Context(), se.idp.Issuer(), "user-1"); err != nil || u.ID != "id-bob" {
		t.Errorf("owner = %v, %v", u, err)
	}
	if !slices.Contains(se.actions(), "identity.link:denied") {
		t.Errorf("audit: %v", se.actions())
	}
}

func TestLinkNeverMatchesByEmail(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	se.idp.ModifyClaims(func(c map[string]any) { c["email"] = "alice@example.com"; c["email_verified"] = true })
	c := se.newClient()
	// Without a link, an e-mail match signs nobody in.
	r := se.flow(c, "/auth/sso/idp/start")
	if r.Header.Get("Location") != "/login?sso_error=not_allowed" {
		t.Errorf("sign-in by e-mail: %q", r.Header.Get("Location"))
	}
}

func TestLinkNeedsSessionAndRecentSignIn(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	anon := se.newClient()
	anon.wantStatus(anon.postEmpty("/auth/sso/idp/link"), http.StatusUnauthorized, "unauthenticated")
	anon.wantStatus(anon.get("/auth/identities"), http.StatusUnauthorized, "unauthenticated")
	anon.wantStatus(anon.delete("/auth/identities/x"), http.StatusUnauthorized, "unauthenticated")

	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	ids := se.identityIDs(c)
	se.advance(10 * time.Minute)
	c.wantStatus(c.postEmpty("/auth/sso/idp/link"), http.StatusUnauthorized, "reauth_required")
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusUnauthorized, "reauth_required")
	c.wantStatus(c.postEmpty("/auth/sso/nope/link"), http.StatusNotFound, "not_found")
	if len(se.identityIDs(c)) != 1 {
		t.Error("an identity was unlinked without a recent sign-in")
	}
}

func TestLinkFlowMustBelongToTheSession(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	se.addUser("bob", "member")
	alice := se.newClient()
	alice.login("alice")
	r := alice.postEmpty("/auth/sso/idp/link")
	cb := se.idp.Authorize(t.Context(), r.str("url"))

	// Bob finishes alice's flow in his browser (with her binding cookie, as
	// far as the flow knows): refused, linked to nobody.
	bob := se.newClient()
	bob.login("bob")
	res := bob.get(cb.RequestURI())
	if res.Status != http.StatusSeeOther || res.Header.Get("Location") != "/login?sso_error=failed" {
		t.Errorf("cross-session link: %d %q", res.Status, res.Header.Get("Location"))
	}
	if _, err := se.users.UserByIdentity(t.Context(), se.idp.Issuer(), "user-1"); err == nil {
		t.Error("the identity was linked")
	}
}

func TestUnlinkIdentity(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	ids := se.identityIDs(c)
	if len(ids) != 1 {
		t.Fatalf("identities: %v", ids)
	}

	// CSRF and the ID are checked.
	token := c.csrf
	c.csrf = ""
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusForbidden, string(webapi.CodeCSRFFailed))
	c.csrf = token
	c.wantStatus(c.delete("/auth/identities/nope"), http.StatusNotFound, "not_found")

	// The account has a password: it may drop its only identity.
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusNoContent, "")
	if n := c.get("/auth/me").json()["identities"]; n != float64(0) {
		t.Errorf("identities after unlinking = %v", n)
	}
	// The provider no longer signs in to the account.
	c2 := se.newClient()
	if r := se.flow(c2, "/auth/sso/idp/start"); r.Header.Get("Location") != "/login?sso_error=not_allowed" {
		t.Errorf("sign-in after unlinking: %q", r.Header.Get("Location"))
	}
	if !slices.Contains(se.actions(), "identity.unlink:success") {
		t.Errorf("audit: %v", se.actions())
	}
}

func TestUnlinkEndsSessionsSignedInThroughTheIdentity(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	ids := se.identityIDs(c)
	sso := se.newClient()
	if r := se.flow(sso, "/auth/sso/idp/start"); r.Header.Get("Location") != "/" {
		t.Fatalf("sign-in through the identity: %q", r.Header.Get("Location"))
	}
	if r := sso.get("/auth/me"); r.json()["authenticated"] != true {
		t.Fatalf("SSO session before unlinking: %s", r.Raw)
	}
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusNoContent, "")
	if r := sso.get("/auth/me"); r.json()["authenticated"] != false {
		t.Errorf("SSO session after unlinking: %s, want signed out", r.Raw)
	}
	if r := c.get("/auth/me"); r.json()["authenticated"] != true {
		t.Errorf("the session that unlinked: %s, want signed in", r.Raw)
	}
}

func TestUnlinkRefusesTheLastWayToSignIn(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, &oidc.JITRules{})
	c := se.newClient()
	se.flow(c, "/auth/sso/idp/start") // creates an SSO-only user
	c.get("/auth/me")
	ids := se.identityIDs(c)
	if len(ids) != 1 {
		t.Fatalf("identities: %v", ids)
	}
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusConflict, "conflict")
	if len(se.identityIDs(c)) != 1 {
		t.Fatal("the last identity was unlinked")
	}
	if !slices.Contains(se.actions(), "identity.unlink:denied") {
		t.Errorf("audit: %v", se.actions())
	}

	// With a second identity, either may go; the last one stays.
	se.idp.ModifyClaims(func(c map[string]any) { c["sub"] = "second" })
	se.linkFlow(c, "")
	ids = se.identityIDs(c)
	if len(ids) != 2 {
		t.Fatalf("identities: %v", ids)
	}
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusNoContent, "")
	c.wantStatus(c.delete("/auth/identities/"+ids[1]), http.StatusConflict, "conflict")
}

func TestIdentitiesEndpointsNeedASupportingStore(t *testing.T) {
	t.Parallel()
	// A store without IdentityLinker: no endpoints, no count.
	se := newSSOEnvWith(t, newIDP(t), nil, func(e *env) {
		e.wrapUsers = func(s webapi.UserStore) webapi.UserStore { return struct{ webapi.UserStore }{s} }
	})
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	c.wantStatus(c.get("/auth/identities"), http.StatusNotFound, "not_found")
	c.wantStatus(c.postEmpty("/auth/sso/idp/link"), http.StatusNotFound, "not_found")
	if n := c.get("/auth/me").json()["identities"]; n != float64(0) {
		t.Errorf("identities = %v", n)
	}
}

func TestLinkNextIsLocalOnly(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	r := se.linkFlow(c, "?next="+url.QueryEscape("https://evil.example/x"))
	if loc := r.Header.Get("Location"); loc != "/" || strings.Contains(loc, "evil") {
		t.Errorf("redirect = %q", loc)
	}
}

// A link start must come from the SPA: a cross-site request (a link, a form,
// a redirect) must not start a flow for the signed-in user, whose cookie the
// browser attaches to a top-level navigation. The flow also makes the provider
// authenticate the user again.
func TestLinkStartIsSameOriginOnly(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")

	// The old shape, a navigation (GET), is not a way to start a flow.
	r := c.do(http.MethodGet, "/auth/sso/idp/link", nil, withHeader("Sec-Fetch-Site", "cross-site"))
	if r.Status == http.StatusSeeOther || r.Header.Get("Location") != "" {
		t.Fatalf("GET link start redirected: %d %q", r.Status, r.Header.Get("Location"))
	}
	for name, opt := range map[string]reqOpt{
		"cross-site": func(r *http.Request) {
			r.Header.Set("Origin", "")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		},
		"foreign":      withHeader("Origin", "https://evil.example"),
		"missing csrf": withHeader("X-CSRF-Token", ""),
	} {
		t.Log(name)
		c.wantStatus(c.do(http.MethodPost, "/auth/sso/idp/link", nil, opt), http.StatusForbidden, "csrf_failed")
	}

	ok := c.postEmpty("/auth/sso/idp/link")
	if ok.Status != http.StatusOK {
		t.Fatalf("same-origin start: %d %s", ok.Status, ok.Raw)
	}
	u, err := url.Parse(ok.str("url"))
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query(); q.Get("prompt") != "login" || q.Get("max_age") != "0" {
		t.Errorf("link flow does not force a fresh sign-in at the provider: %v", q)
	}
}
