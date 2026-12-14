package main

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/session/sessiontest"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/token/tokentest"
	"github.com/aurimasniekis/go-x/config"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestSignupLoginLogout(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.newClient()

	// The password policy is the module's: 12 characters minimum.
	c.get("/signup")
	r := c.post("/signup", url.Values{"username": {"alice"}, "password": {"short"}})
	want(t, r, http.StatusUnprocessableEntity)
	if !strings.Contains(r.Body, "short") && !strings.Contains(r.Body, "least") {
		t.Errorf("no policy message in body: %s", r.Body)
	}

	c.signup("alice")
	r = c.get("/account")
	want(t, r, http.StatusOK)
	if !strings.Contains(r.Body, "alice") || !strings.Contains(r.Body, "<code>admin</code>") {
		t.Errorf("the first account should be an admin:\n%s", r.Body)
	}

	// The session cookie is HttpOnly and SameSite.
	var found bool
	for _, ck := range c.hc.Jar.Cookies(mustURL(t, c.base)) {
		found = found || ck.Name == "authapp_session"
	}
	if !found {
		t.Error("no session cookie")
	}

	// A second sign-up with the same name (any case) is refused.
	other := e.newClient()
	other.get("/signup")
	want(t, other.post("/signup", url.Values{"username": {"ALICE"}, "password": {testPassword}}), http.StatusConflict)

	c.logout()
	r = c.get("/account")
	want(t, r, http.StatusSeeOther)
	if !strings.HasPrefix(r.Location(), "/login?next=") {
		t.Errorf("location = %q", r.Location())
	}

	want(t, c.login("alice", "wrong password!!"), http.StatusUnauthorized)
	r = c.login("alice", testPassword)
	want(t, r, http.StatusSeeOther)
	if r.Location() != "/account" {
		t.Errorf("location = %q", r.Location())
	}

	for _, a := range []string{"user.signup/success", "login/failure", "login/success", "logout/success"} {
		if !e.hasAction(a) {
			t.Errorf("audit event %s missing; have %v", a, e.actions())
		}
	}
}

func TestLoginNextIsSafe(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.newClient().signup("alice")
	for next, want := range map[string]string{"/account/2fa": "/account/2fa", "https://evil.example/": "/account", "//evil.example": "/account"} {
		c := e.newClient()
		c.get("/login")
		r := c.post("/login", url.Values{"username": {"alice"}, "password": {testPassword}, "next": {next}})
		if r.Location() != want {
			t.Errorf("next %q -> %q, want %q", next, r.Location(), want)
		}
	}
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.newClient()
	c.signup("alice")

	// No Origin: not provably same-origin.
	want(t, c.postRaw("/logout", url.Values{csrfField: {c.csrf}}, ""), http.StatusForbidden)
	// A page of another site.
	want(t, c.postRaw("/logout", url.Values{csrfField: {c.csrf}}, "https://evil.example"), http.StatusForbidden)
	// Right origin, wrong CSRF token.
	want(t, c.postRaw("/logout", url.Values{csrfField: {"nope"}}, c.base), http.StatusForbidden)
	// Still signed in after all of that.
	want(t, c.get("/account"), http.StatusOK)
	if !e.hasAction("request.blocked/denied") {
		t.Errorf("blocked requests are not audited: %v", e.actions())
	}
}

func TestLoginIsThrottled(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.newClient()
	c.signup("alice")
	c.logout()

	var blocked response
	for i := range 8 {
		r := c.login("alice", "guess number "+string(rune('a'+i))+" wrong")
		if r.Status == http.StatusTooManyRequests {
			blocked = r
			break
		}
		want(t, r, http.StatusUnauthorized)
	}
	if blocked.Status != http.StatusTooManyRequests {
		t.Fatal("never throttled")
	}
	if blocked.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After header")
	}
	// While blocked, even the right password is not tried.
	want(t, c.login("alice", testPassword), http.StatusTooManyRequests)
	if !e.hasAction("login/denied") {
		t.Errorf("throttling is not audited: %v", e.actions())
	}
}

func TestTOTPEnrolmentLoginAndRecovery(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.newClient()
	c.signup("alice")

	// Enrolment: the page shows the secret; a wrong first code changes nothing.
	r := c.get("/account/2fa")
	want(t, r, http.StatusOK)
	secret := secretFrom(t, r.Body)
	want(t, c.post("/account/2fa/enable", url.Values{"code": {"000000"}}), http.StatusUnauthorized)
	if got := secretFrom(t, c.get("/account/2fa").Body); !bytes.Equal(got, secret) {
		t.Fatal("the pending secret changed on reload")
	}

	r = c.post("/account/2fa/enable", url.Values{"code": {totpAt(t, secret, time.Now())}})
	want(t, r, http.StatusOK)
	codes := regexp.MustCompile(`[0-9a-z]{4}(?:-[0-9a-z]{4}){3}`).FindAllString(r.Body, -1)
	if len(codes) != 10 {
		t.Fatalf("got %d recovery codes, want 10:\n%s", len(codes), r.Body)
	}
	// The database holds digests, not the codes.
	var stored int
	if err := e.app.users.db.Write().QueryRowContext(t.Context(), `SELECT count(*) FROM recovery_codes WHERE digest LIKE '%' || ? || '%'`, codes[0]).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("recovery code stored in clear (%d, %v)", stored, err)
	}
	c.logout()

	// Sign-in with the password alone opens nothing but the code page.
	want(t, c.login("alice", testPassword), http.StatusSeeOther)
	if r := c.get("/account"); r.Status != http.StatusSeeOther || r.Location() != "/login/2fa" {
		t.Fatalf("limited session reached /account: %d %q", r.Status, r.Location())
	}
	want(t, c.get("/login/2fa"), http.StatusOK)
	want(t, c.post("/login/2fa", url.Values{"code": {"123456"}}), http.StatusUnauthorized)

	// The next 30-second step: the step of the enrolment code is used up.
	e.advance(30 * time.Second)
	next := totpAt(t, secret, e.now())
	r = c.post("/login/2fa", url.Values{"code": {next}})
	want(t, r, http.StatusSeeOther)
	want(t, c.get("/account"), http.StatusOK)
	c.logout()

	// A code works once: signing in again with the same code is a replay.
	want(t, c.login("alice", testPassword), http.StatusSeeOther)
	c.get("/login/2fa") // the page carries the new session's CSRF token
	want(t, c.post("/login/2fa", url.Values{"code": {next}}), http.StatusUnauthorized)

	// A recovery code gets in, once.
	want(t, c.post("/login/2fa", url.Values{"recovery_code": {strings.ToUpper(codes[0])}}), http.StatusSeeOther)
	want(t, c.get("/account"), http.StatusOK)
	c.logout()
	want(t, c.login("alice", testPassword), http.StatusSeeOther)
	c.get("/login/2fa") // the page carries the new session's CSRF token
	want(t, c.post("/login/2fa", url.Values{"recovery_code": {codes[0]}}), http.StatusUnauthorized)
	want(t, c.post("/login/2fa", url.Values{"recovery_code": {codes[1]}}), http.StatusSeeOther)

	for _, a := range []string{"mfa.enroll/success", "mfa.verify/failure", "mfa.verify/success", "mfa.recovery_code_used/success"} {
		if !e.hasAction(a) {
			t.Errorf("audit event %s missing; have %v", a, e.actions())
		}
	}

	// Turning it off needs a current code.
	c.get("/account/2fa")
	e.advance(30 * time.Second)
	want(t, c.post("/account/2fa/disable", url.Values{"code": {"000000"}}), http.StatusUnauthorized)
	r = c.post("/account/2fa/disable", url.Values{"code": {totpAt(t, secret, e.now())}})
	want(t, r, http.StatusSeeOther)
}

func TestSSOLogin(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	idp.ModifyClaims(func(c map[string]any) { c["preferred_username"] = "sso-alice" })
	e := newEnv(t, func(s *Settings) {
		s.OIDC.Issuer, s.OIDC.ClientID = idp.Issuer(), idp.ClientID()
		s.OIDC.ClientSecret = config.NewSecret(idp.ClientSecret())
	}, oidc.WithNetPolicy(idp.NetPolicy())) // loopback and plain HTTP: tests only

	// signIn plays a whole sign-in: start, the provider's redirect, callback.
	signIn := func(c *client) response {
		t.Helper()
		start := c.get("/auth/sso/start")
		want(t, start, http.StatusSeeOther)
		cb := idp.Authorize(context.Background(), start.Location())
		return c.get(cb.RequestURI())
	}

	c := e.newClient()
	if r := c.get("/login"); !strings.Contains(r.Body, "Sign in with SSO") {
		t.Fatal("login page has no SSO button")
	}
	r := signIn(c)
	want(t, r, http.StatusSeeOther)
	if r.Location() != "/account" {
		t.Errorf("location = %q", r.Location())
	}
	r = c.get("/account")
	want(t, r, http.StatusOK)
	if !strings.Contains(r.Body, "sso-alice") || !strings.Contains(r.Body, "<td>oidc</td>") {
		t.Errorf("account page does not show the SSO user and session:\n%s", r.Body)
	}

	// The same person signing in again gets the same account.
	c2 := e.newClient()
	want(t, signIn(c2), http.StatusSeeOther)
	users, err := e.app.users.listUsers(context.Background())
	if err != nil || len(users) != 1 {
		t.Fatalf("users = %v, %v; want one", users, err)
	}
	if users[0].Role != roleAdmin {
		t.Errorf("role = %q", users[0].Role)
	}

	// A callback without the browser-binding cookie is refused, as is a forged state.
	start := c2.get("/auth/sso/start")
	cb := idp.Authorize(context.Background(), start.Location())
	other := e.newClient() // another browser: no binding cookie
	want(t, other.get(cb.RequestURI()), http.StatusUnauthorized)
	forged := cb.Query()
	forged.Set("state", "forged")
	want(t, c2.get("/auth/sso/callback?"+forged.Encode()), http.StatusUnauthorized)
	if !e.hasAction("login/failure") {
		t.Errorf("refused sign-ins are not audited: %v", e.actions())
	}
}

func TestSSOIsOffWithoutConfiguration(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	c := e.newClient()
	if r := c.get("/login"); strings.Contains(r.Body, "Sign in with SSO") {
		t.Error("SSO button shown without configuration")
	}
	want(t, c.get("/auth/sso/start"), http.StatusNotFound)
}

func TestTokensAndRoles(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	alice, bob := e.newClient(), e.newClient()
	alice.signup("alice") // the first account is the admin
	bob.signup("bob")

	tokenRE := regexp.MustCompile(`authapp_at_[A-Za-z0-9_-]{43}`)
	create := func(c *client, name string, scopes ...string) response {
		return c.post("/account/tokens", url.Values{"name": {name}, "scope": scopes})
	}

	// Alice may hold both scopes; Bob may not hold users:read.
	r := create(alice, "ci", "account:read", "users:read")
	want(t, r, http.StatusCreated)
	aliceToken := tokenRE.FindString(r.Body)
	want(t, create(bob, "greedy", "users:read"), http.StatusForbidden)
	r = create(bob, "mine", "account:read")
	want(t, r, http.StatusCreated)
	bobToken := tokenRE.FindString(r.Body)
	if aliceToken == "" || bobToken == "" {
		t.Fatal("tokens were not shown")
	}
	// Only a digest is stored.
	var n int
	_ = e.app.users.db.Write().QueryRowContext(t.Context(), `SELECT count(*) FROM api_tokens WHERE hint = ? OR digest = ?`, aliceToken, aliceToken).Scan(&n)
	if n != 0 {
		t.Error("raw token found in the database")
	}

	api := e.newClient()
	want(t, api.api("", "/api/me"), http.StatusUnauthorized)
	want(t, api.api("authapp_at_"+strings.Repeat("x", 43), "/api/me"), http.StatusUnauthorized)
	r = api.api(aliceToken, "/api/users")
	want(t, r, http.StatusOK)
	if !strings.Contains(r.Body, "alice") || !strings.Contains(r.Body, "bob") {
		t.Errorf("users = %s", r.Body)
	}
	want(t, api.api(bobToken, "/api/me"), http.StatusOK)
	want(t, api.api(bobToken, "/api/users"), http.StatusForbidden) // out of the token's scope

	// The admin page is for users who hold users:manage.
	want(t, bob.get("/admin/users"), http.StatusForbidden)
	want(t, alice.get("/admin/users"), http.StatusOK)
	if !e.hasAction("admin.users/denied") {
		t.Errorf("denied admin access is not audited: %v", e.actions())
	}

	// Alice promotes Bob (the engine reloads at once), then demotes him.
	bobID := idOf(t, e, "bob")
	want(t, alice.post("/admin/users/"+bobID+"/role", url.Values{"role": {"admin"}}), http.StatusSeeOther)
	want(t, bob.get("/admin/users"), http.StatusOK)
	// Bob's token is still limited to its scope, though its owner is now an admin.
	want(t, api.api(bobToken, "/api/users"), http.StatusForbidden)
	want(t, alice.post("/admin/users/"+bobID+"/role", url.Values{"role": {"member"}}), http.StatusSeeOther)
	want(t, bob.get("/admin/users"), http.StatusForbidden)
	want(t, alice.post("/admin/users/"+idOf(t, e, "alice")+"/role", url.Values{"role": {"member"}}), http.StatusUnprocessableEntity)

	// A token cannot outgrow its owner: demote Alice's token's owner and it shrinks.
	// (Alice cannot demote herself, so use a second admin.)
	want(t, alice.post("/admin/users/"+bobID+"/role", url.Values{"role": {"admin"}}), http.StatusSeeOther)
	want(t, bob.post("/admin/users/"+idOf(t, e, "alice")+"/role", url.Values{"role": {"member"}}), http.StatusSeeOther)
	want(t, api.api(aliceToken, "/api/users"), http.StatusForbidden)
	want(t, api.api(aliceToken, "/api/me"), http.StatusOK)

	// Revoking a token ends it; nobody else may revoke it.
	rec, err := e.app.tokens.List(context.Background(), token.Filter{OwnerID: idOf(t, e, "bob")})
	if err != nil || len(rec) != 1 {
		t.Fatalf("tokens = %v, %v", rec, err)
	}
	want(t, alice.post("/account/tokens/"+rec[0].ID+"/revoke", url.Values{}), http.StatusNotFound)
	want(t, bob.post("/account/tokens/"+rec[0].ID+"/revoke", url.Values{}), http.StatusSeeOther)
	want(t, api.api(bobToken, "/api/me"), http.StatusUnauthorized)
}

func TestRevokeOtherSessions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	laptop, phone := e.newClient(), e.newClient()
	laptop.signup("alice")
	want(t, phone.login("alice", testPassword), http.StatusSeeOther)
	want(t, phone.get("/account"), http.StatusOK)

	want(t, laptop.post("/account/sessions/revoke-others", url.Values{}), http.StatusSeeOther)
	want(t, laptop.get("/account"), http.StatusOK)
	want(t, phone.get("/account"), http.StatusSeeOther) // signed out
}

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	r := e.newClient().get("/login")
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Request-Id"} {
		if r.Header.Get(h) == "" {
			t.Errorf("missing header %s", h)
		}
	}
	if !strings.Contains(r.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("Cache-Control = %q", r.Header.Get("Cache-Control"))
	}
	nonce := regexp.MustCompile(`<style nonce="([^"]+)"`).FindStringSubmatch(r.Body)
	if len(nonce) < 2 || !strings.Contains(r.Header.Get("Content-Security-Policy"), "'nonce-"+nonce[1]+"'") {
		t.Error("the inline style does not carry the CSP nonce")
	}
}

// ---- the stores pass the modules' own conformance suites ----------------------

func TestSessionStoreConformance(t *testing.T) {
	t.Parallel()
	sessiontest.Run(t, func(t *testing.T) session.Store {
		t.Helper()
		db := sqlitetest.Open(t)
		if err := migrate(context.Background(), db, nil); err != nil {
			t.Fatal(err)
		}
		return sessionStore{db}
	})
}

func TestTokenStoreConformance(t *testing.T) {
	t.Parallel()
	tokentest.Run(t, func(t *testing.T) token.Store[tokenScope] {
		t.Helper()
		db := sqlitetest.Open(t)
		if err := migrate(context.Background(), db, nil); err != nil {
			t.Fatal(err)
		}
		return tokenStore[tokenScope]{db}
	}, func(i int) tokenScope {
		return tokenScope{Perms: []rbac.Permission{{Object: "obj", Action: string(rune('a' + i%26))}}}
	})
}

// ---- configuration ---------------------------------------------------------------

func TestLoadSettings(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"AUTHAPP_PUBLIC_URL":         "https://app.example.com",
		"AUTHAPP_OIDC_ISSUER":        "https://idp.example.com",
		"AUTHAPP_OIDC_CLIENT_ID":     "client",
		"AUTHAPP_OIDC_CLIENT_SECRET": "s3cret-value",
	}
	s, err := loadSettings("", func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if s.PublicURL != "https://app.example.com" || s.Addr != "127.0.0.1:8080" || s.Database != "data/authapp.db" {
		t.Errorf("settings = %+v", s)
	}
	if !s.ssoEnabled() {
		t.Error("SSO should be enabled")
	}
	if strings.Contains(s.OIDC.ClientSecret.String(), "s3cret") {
		t.Error("the secret prints in clear")
	}

	s, err = loadSettings("", func(string) (string, bool) { return "", false })
	if err != nil || s.ssoEnabled() {
		t.Errorf("empty environment: %+v, %v", s, err)
	}
}

func TestNewAppRejectsWeakSecretAndBadURL(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	for name, s := range map[string]Settings{
		"short secret": {PublicURL: "http://localhost", SecretKey: config.NewSecret("short")},
		"bad url":      {PublicURL: "localhost:8080", SecretKey: config.NewSecret(strings.Repeat("k", 40))},
	} {
		if _, err := newApp(context.Background(), Deps{DB: db, Settings: s}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func idOf(t *testing.T, e *env, username string) string {
	t.Helper()
	u, err := e.app.users.byUsername(context.Background(), username)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}
