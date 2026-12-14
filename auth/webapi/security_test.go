package webapi_test

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// unsafeRoutes lists every unsafe endpoint a signed-in browser can call.
var unsafeRoutes = []struct {
	method, path string
	body         any
}{
	{http.MethodPost, "/auth/login", map[string]string{"username": "alice", "password": goodPassword}},
	{http.MethodPost, "/auth/login/2fa", map[string]string{"code": "123456"}},
	{http.MethodPost, "/auth/logout", nil},
	{http.MethodPost, "/auth/logout/others", nil},
	{http.MethodPost, "/auth/reauth", map[string]string{"password": goodPassword}},
	{http.MethodPost, "/auth/password", map[string]string{"current_password": goodPassword, "new_password": "another long passphrase"}},
	{http.MethodPost, "/auth/2fa/enroll", nil},
	{http.MethodPost, "/auth/2fa/confirm", map[string]string{"code": "123456"}},
	{http.MethodPost, "/auth/2fa/disable", nil},
	{http.MethodPost, "/auth/2fa/recovery-codes", nil},
	{http.MethodDelete, "/auth/sessions/some-id", nil},
	{http.MethodPost, "/auth/tokens", map[string]any{"name": "ci"}},
	{http.MethodDelete, "/auth/tokens/some-id", nil},
	{http.MethodPost, "/app/sensitive", nil},
}

func TestCSRFOnEveryUnsafeCookieRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	for i, rt := range unsafeRoutes {
		// One user per route: some routes end the user's other sessions.
		name := "user" + strconv.Itoa(i)
		e.addUser(name, "member")
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			t.Parallel()
			c := e.newClient()
			c.login(name)
			token := c.csrf

			// No token and a wrong token: refused before any handler ran.
			c.csrf = ""
			if r := c.do(rt.method, rt.path, rt.body); r.Status != http.StatusForbidden || r.code() != string(webapi.CodeCSRFFailed) {
				t.Errorf("no token: %d %s", r.Status, r.Raw)
			}
			c.csrf = token[:len(token)-1] + "A"
			if token[len(token)-1] == 'A' {
				c.csrf = token[:len(token)-1] + "B"
			}
			if r := c.do(rt.method, rt.path, rt.body); r.Status != http.StatusForbidden || r.code() != string(webapi.CodeCSRFFailed) {
				t.Errorf("wrong token: %d %s", r.Status, r.Raw)
			}
			// The token of another session is wrong too.
			other := e.newClient()
			other.login(name)
			c.csrf = other.csrf
			if r := c.do(rt.method, rt.path, rt.body); r.Status != http.StatusForbidden || r.code() != string(webapi.CodeCSRFFailed) {
				t.Errorf("other session's token: %d %s", r.Status, r.Raw)
			}
			// The right token gets past the guard (whatever the handler says).
			c.csrf = token
			if r := c.do(rt.method, rt.path, rt.body); r.code() == string(webapi.CodeCSRFFailed) {
				t.Errorf("right token refused: %d %s", r.Status, r.Raw)
			}
		})
	}
}

func TestSameOriginRequired(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	body := map[string]string{"username": "alice", "password": goodPassword}
	for name, hdr := range map[string][]reqOpt{
		"other origin":          {withHeader("Origin", "https://evil.example")},
		"null origin":           {withHeader("Origin", "null")},
		"origin lookalike":      {withHeader("Origin", e.srv.URL+".evil.example")},
		"no origin, cross-site": {withHeader("Origin", ""), withHeader("Sec-Fetch-Site", "cross-site")},
	} {
		c := e.newClient()
		c.noOrigin = true
		// A cross-site sign-in form is refused even without a session.
		r := c.do(http.MethodPost, "/auth/login", body, hdr...)
		if r.Status != http.StatusForbidden || r.code() != string(webapi.CodeCSRFFailed) {
			t.Errorf("%s: %d %s", name, r.Status, r.Raw)
		}
		if c.cookieValue("session") != "" {
			t.Errorf("%s: a cookie was set", name)
		}
	}
	// No Origin and no Sec-Fetch-Site: not provably same-origin.
	c := e.newClient()
	c.noOrigin = true
	c.wantStatus(c.post("/auth/login", body), http.StatusForbidden, string(webapi.CodeCSRFFailed))
	// Sec-Fetch-Site same-origin is enough.
	c.wantStatus(c.do(http.MethodPost, "/auth/login", body, withHeader("Sec-Fetch-Site", "same-origin")), http.StatusOK, "")
	// Safe methods are not guarded, and a cross-site GET changes nothing.
	c.wantStatus(c.do(http.MethodGet, "/auth/me", nil, withHeader("Origin", "https://evil.example")), http.StatusOK, "")
}

func TestBearerRequestsNeedNoCSRF(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	raw := c.post("/auth/tokens", map[string]any{"name": "ci"}).str("token")

	api := e.newClient()
	api.noOrigin = true // no Origin, no Sec-Fetch-Site, no cookie, no CSRF token
	api.wantStatus(api.do(http.MethodPost, "/api/write", nil, bearer(raw)), http.StatusOK, "")
	// The very same request through the cookie chain would be refused.
	api.wantStatus(api.postEmpty("/app/sensitive"), http.StatusForbidden, string(webapi.CodeCSRFFailed))
}

func TestSessionCookieAttributes(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+"/auth/login", strings.NewReader(`{"username":"alice","password":"`+goodPassword+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", e.srv.URL)
	res, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	var found bool
	for _, ck := range res.Cookies() {
		if ck.Name == "session" {
			found = true
			if !ck.HttpOnly || ck.Path != "/" || ck.Domain != "" || ck.SameSite != http.SameSiteLaxMode {
				t.Errorf("cookie = %+v", ck)
			}
		}
	}
	if !found {
		t.Fatal("no session cookie")
	}
	// The body never carries the session token.
	if strings.Contains(string(mustRead(t, c.get("/auth/me"))), c.cookieValue("session")) {
		t.Error("session token in a response body")
	}
}

func mustRead(t *testing.T, r resp) []byte {
	t.Helper()
	return r.Raw
}

func TestLoginBackoffRetryAfter(t *testing.T) {
	t.Parallel()
	// A clock that only moves when the test says so.
	var now time.Time
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		clk := func() time.Time { return now }
		*o = append(*o, webapi.WithThrottle(ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(clk))))
	})
	e.addUser("alice", "member")
	c := e.newClient()
	bad := map[string]string{"username": "alice", "password": "wrong wrong wrong"}
	var limited resp
	for i := range 10 {
		r := c.post("/auth/login", bad)
		if r.Status == http.StatusTooManyRequests {
			limited = r
			if i < 3 {
				t.Fatalf("throttled after only %d failures", i)
			}
			break
		}
		c.wantStatus(r, http.StatusUnauthorized, string(webapi.CodeInvalidCredentials))
	}
	if limited.Status == 0 {
		t.Fatal("never throttled")
	}
	if limited.code() != "rate_limited" {
		t.Errorf("code = %q", limited.code())
	}
	secs, err := strconv.Atoi(limited.Header.Get("Retry-After"))
	if err != nil || secs < 1 {
		t.Fatalf("Retry-After = %q", limited.Header.Get("Retry-After"))
	}
	// While blocked, even the right password is refused: it is not a way around.
	r := c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	c.wantStatus(r, http.StatusTooManyRequests, "rate_limited")
	// The network is blocked too: another account from the same address.
	e.addUser("carol", "member")
	c.wantStatus(c.post("/auth/login", map[string]string{"username": "carol", "password": goodPassword}), http.StatusTooManyRequests, "rate_limited")
	// After the wait the right password works.
	now = now.Add(time.Duration(secs+1) * time.Second)
	c.wantStatus(c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword}), http.StatusOK, "")
}

func TestSecondFactorBackoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		*o = append(*o, webapi.WithThrottle(ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(time.Now))))
	})
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	c.enableTOTP()
	c.postEmpty("/auth/logout")
	c.wantStatus(c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword}), http.StatusOK, "")
	var sawLimit bool
	for range 12 {
		r := c.post("/auth/login/2fa", map[string]string{"code": "000000"})
		if r.Status == http.StatusTooManyRequests {
			sawLimit = true
			if r.Header.Get("Retry-After") == "" {
				t.Error("no Retry-After")
			}
			break
		}
	}
	if !sawLimit {
		t.Error("code guessing is not throttled")
	}
}

func TestNew(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	good := webapi.Config{
		PublicURL: "https://app.example.com", Users: e.users, Sessions: e.sessions, RBAC: e.rbac, Domain: "app",
		RecoveryKey: e.secret,
	}
	if _, err := webapi.New(good); err != nil {
		t.Fatalf("good config: %v", err)
	}
	for name, tc := range map[string]struct {
		mut  func(*webapi.Config)
		opts []webapi.Option
	}{
		"no users":         {mut: func(c *webapi.Config) { c.Users = nil }},
		"no sessions":      {mut: func(c *webapi.Config) { c.Sessions = nil }},
		"no rbac":          {mut: func(c *webapi.Config) { c.RBAC = nil }},
		"no domain":        {mut: func(c *webapi.Config) { c.Domain = "" }},
		"short key":        {mut: func(c *webapi.Config) { c.RecoveryKey = []byte("short") }},
		"bad public url":   {mut: func(c *webapi.Config) { c.PublicURL = "app.example.com" }},
		"url with path":    {mut: func(c *webapi.Config) { c.PublicURL = "https://app.example.com/app" }},
		"bad prefix":       {opts: []webapi.Option{webapi.WithPrefix("auth")}},
		"slash prefix":     {opts: []webapi.Option{webapi.WithPrefix("/auth/")}},
		"bad token ttl":    {opts: []webapi.Option{webapi.WithTokenTTL(time.Hour, time.Minute)}},
		"bad sso path":     {opts: []webapi.Option{webapi.WithSSOPaths("//evil.example", "/login")}},
		"provider no oidc": {opts: []webapi.Option{webapi.WithOIDC(nil, webapi.SSOProvider{})}},
	} {
		cfg := good
		if tc.mut != nil {
			tc.mut(&cfg)
		}
		if _, err := webapi.New(cfg, tc.opts...); err == nil || !strings.Contains(err.Error(), "invalid option") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestCustomPrefixAndCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		*o = append(*o, webapi.WithPrefix("/api/v1/auth"))
	})
	e.addUser("alice", "member")
	c := e.newClient()
	c.wantStatus(c.get("/api/v1/auth/me"), http.StatusOK, "")
	r := c.post("/api/v1/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	c.wantStatus(r, http.StatusOK, "")
	if e.api.Prefix() != "/api/v1/auth" {
		t.Errorf("Prefix = %q", e.api.Prefix())
	}
}

func TestUserNeverPrintsCredentials(t *testing.T) {
	t.Parallel()
	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("user", "user", webapi.User{ID: "u1", Username: "alice", PasswordHash: "$argon2id$secret-hash"})
	if strings.Contains(logged.String(), "secret") || !strings.Contains(logged.String(), "alice") {
		t.Errorf("User logs as %q", logged.String())
	}
	u := webapi.User{ID: "u1", Username: "alice", PasswordHash: "$argon2id$secret-hash", TOTPSecret: []byte("topsecret")}
	for _, got := range []string{sprint("%v", u), sprint("%+v", u), sprint("%#v", u)} {
		if strings.Contains(got, "secret") || !strings.Contains(got, "alice") {
			t.Errorf("User prints as %q", got)
		}
	}
}
