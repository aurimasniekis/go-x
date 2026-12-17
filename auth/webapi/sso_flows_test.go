package webapi_test

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

func meUserID(t *testing.T, c *client) string {
	t.Helper()
	u, _ := c.get("/auth/me").json()["user"].(map[string]any)
	id, _ := u["id"].(string)
	return id
}

// refusedCallback begins a flow (a redirect or a link start), lets the
// provider approve it and plays the callback with a tampered state, so the
// callback is refused.
func (se *ssoEnv) refusedCallback(c *client, begin func() resp) resp {
	se.t.Helper()
	r := begin()
	target := r.Header.Get("Location")
	if r.Status == http.StatusOK {
		target = r.str("url")
	}
	cb := se.idp.Authorize(se.t.Context(), target)
	q := cb.Query()
	q.Set("state", "AAAA"+q.Get("state"))
	return c.get(cb.Path + "?" + q.Encode())
}

func TestSSOFlowPathsDefaultToTheGeneralOnes(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	r := se.refusedCallback(c, func() resp { return c.postEmpty("/auth/sso/idp/link") })
	if loc := r.Header.Get("Location"); loc != "/login?sso_error=failed" {
		t.Errorf("link failure = %q, want the general failure path without sso_flow", loc)
	}
}

func TestSSOLinkAndReauthHavePathsOfTheirOwn(t *testing.T) {
	t.Parallel()
	se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, nil,
		webapi.WithSSOPaths("/", "/login"),
		webapi.WithSSOLinkPaths("/settings/linked", "/settings?tab=security"),
		webapi.WithSSOReauthPaths("/reauthed", "/reauth-failed"))
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")

	// Failure of each flow.
	r := se.refusedCallback(c, func() resp { return c.postEmpty("/auth/sso/idp/link") })
	if loc := r.Header.Get("Location"); loc != "/settings?sso_error=failed&tab=security" {
		t.Errorf("link failure = %q", loc)
	}
	r = se.refusedCallback(c, func() resp { return c.get("/auth/sso/idp/start?reauth=1") })
	if loc := r.Header.Get("Location"); loc != "/reauth-failed?sso_error=failed" {
		t.Errorf("reauth failure = %q", loc)
	}
	// A sign-in keeps the general path, also after the marker of a flow that
	// was never finished is gone.
	other := se.newClient()
	r = se.refusedCallback(other, func() resp { return other.get("/auth/sso/idp/start") })
	if loc := r.Header.Get("Location"); loc != "/login?sso_error=failed" {
		t.Errorf("login failure = %q", loc)
	}
	// The audit action follows the flow.
	for _, want := range []string{"identity.link:failure", "session.reauth:failure", "login:failure"} {
		found := false
		for _, a := range se.actions() {
			found = found || a == want
		}
		if !found {
			t.Errorf("audit lacks %s: %v", want, se.actions())
		}
	}

	// Success of a link goes to its success path, unless next says otherwise.
	r = se.linkFlow(c, "")
	if loc := r.Header.Get("Location"); loc != "/settings/linked" {
		t.Errorf("link success = %q", loc)
	}
	r = se.linkFlow(c, "?next=/elsewhere")
	if loc := r.Header.Get("Location"); loc == "" {
		t.Errorf("second link: %d", r.Status)
	}
}

func TestSSOReauthSuccessPath(t *testing.T) {
	t.Parallel()
	se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, nil, webapi.WithSSOReauthPaths("/reauthed", ""))
	c := se.newClient()
	if r := se.flow(c, "/auth/sso/idp/start"); r.Header.Get("Location") != "/" {
		t.Fatalf("sign-in: %q", r.Header.Get("Location"))
	}
	if r := se.flow(c, "/auth/sso/idp/start?reauth=1"); r.Header.Get("Location") != "/reauthed" {
		t.Errorf("reauth success = %q", r.Header.Get("Location"))
	}
}

func TestSSOFlowParam(t *testing.T) {
	t.Parallel()
	se := newSSOEnvWith(t, newIDP(t), nil, nil, webapi.WithSSOFlowParam(true))
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	for name, tc := range map[string]struct {
		c     *client
		begin func(*client) resp
		want  string
	}{
		"link":   {c, func(c *client) resp { return c.postEmpty("/auth/sso/idp/link") }, "/login?sso_error=failed&sso_flow=link"},
		"reauth": {c, func(c *client) resp { return c.get("/auth/sso/idp/start?reauth=1") }, "/login?sso_error=failed&sso_flow=reauth"},
		"login":  {se.newClient(), func(c *client) resp { return c.get("/auth/sso/idp/start") }, "/login?sso_error=failed&sso_flow=login"},
	} {
		r := se.refusedCallback(tc.c, func() resp { return tc.begin(tc.c) })
		if loc := r.Header.Get("Location"); loc != tc.want {
			t.Errorf("%s: %q, want %q", name, loc, tc.want)
		}
	}
	// A refusal that finds the flow (not allowed) names the flow too.
	other := se.newClient()
	if r := se.flow(other, "/auth/sso/idp/start"); r.Header.Get("Location") != "/login?sso_error=not_allowed&sso_flow=login" {
		t.Errorf("not allowed: %q", r.Header.Get("Location"))
	}
	// A start over the limit says which flow it was.
	ipOf := func(*http.Request) netip.Addr { return netip.MustParseAddr("203.0.113.9") }
	lim := newSSOEnvWith(t, newIDP(t), nil, nil, webapi.WithSSOFlowParam(true), webapi.WithClientIP(ipOf), webapi.WithSSOStartLimit(0.001, 1))
	lc := lim.newClient()
	lc.get("/auth/sso/idp/start")
	if loc := lc.get("/auth/sso/idp/start").Header.Get("Location"); loc != "/login?sso_error=rate_limited&sso_flow=login" {
		t.Errorf("rate limited: %q", loc)
	}
}

func TestSSOFlowPathOptionsValidated(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]webapi.Option{
		"link success":   webapi.WithSSOLinkPaths("https://evil.example", ""),
		"link failure":   webapi.WithSSOLinkPaths("", "//evil.example"),
		"reauth success": webapi.WithSSOReauthPaths("javascript:x", ""),
		"reauth failure": webapi.WithSSOReauthPaths("", "/a b"),
	} {
		if _, err := webapi.New(webapi.Config{}, o); err == nil || !strings.Contains(err.Error(), "invalid option") {
			t.Errorf("%s: err = %v, want ErrInvalidOption", name, err)
		}
	}
}

func TestLinkStartRateLimitIsProblemJSON(t *testing.T) {
	t.Parallel()
	ipOf := func(*http.Request) netip.Addr { return netip.MustParseAddr("203.0.113.9") }
	se := newSSOEnvWith(t, newIDP(t), nil, nil, webapi.WithClientIP(ipOf), webapi.WithSSOStartLimit(0.001, 1))
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	if r := c.postEmpty("/auth/sso/idp/link"); r.Status != http.StatusOK {
		t.Fatalf("first start: %d %s", r.Status, r.Raw)
	}
	r := c.postEmpty("/auth/sso/idp/link")
	if r.Status != http.StatusTooManyRequests || r.code() != "rate_limited" || r.Header.Get("Retry-After") == "" || r.Header.Get("Location") != "" {
		t.Fatalf("limited link start: %d %q Retry-After %q Location %q", r.Status, r.Raw, r.Header.Get("Retry-After"), r.Header.Get("Location"))
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
		t.Errorf("Content-Type = %q", ct)
	}
	// The browser flow keeps redirecting.
	b := se.newClient()
	if r := b.get("/auth/sso/idp/start"); r.Status != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "sso_error=rate_limited") {
		t.Errorf("browser start: %d %q", r.Status, r.Header.Get("Location"))
	}
}

func TestLinkStartProviderDownIsProblemJSON(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	se := newSSOEnvWith(t, idp, nil, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	idp.ModifyDiscovery(func(d map[string]any) { delete(d, "authorization_endpoint") })
	r := c.postEmpty("/auth/sso/idp/link")
	if r.Status != http.StatusServiceUnavailable || r.code() != "unavailable" || r.Header.Get("Location") != "" {
		t.Fatalf("link start with the provider down: %d %s", r.Status, r.Raw)
	}
	if r := c.get("/auth/sso/idp/start"); r.Status != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "sso_error=unavailable") {
		t.Errorf("browser start: %d %q", r.Status, r.Header.Get("Location"))
	}
}

func TestLinkStartWithoutClientAddressIsProblemJSON(t *testing.T) {
	t.Parallel()
	se := newSSOEnvWith(t, newIDP(t), nil, nil, webapi.WithClientIP(func(*http.Request) netip.Addr { return netip.Addr{} }))
	se.addUser("alice", "member")
	c := se.newClient()
	r := c.postEmpty("/auth/sso/idp/link")
	if r.Status != http.StatusServiceUnavailable || r.code() != "unavailable" {
		t.Errorf("%d %s", r.Status, r.Raw)
	}
}

func TestLinkNextInTheBody(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	finish := func(r resp) resp {
		t.Helper()
		if r.Status != http.StatusOK {
			t.Fatalf("link start: %d %s", r.Status, r.Raw)
		}
		return c.get(se.idp.Authorize(t.Context(), r.str("url")).RequestURI())
	}
	for name, tc := range map[string]struct{ path, next, want string }{
		"body only":          {"/auth/sso/idp/link", "/settings/security", "/settings/security"},
		"query wins":         {"/auth/sso/idp/link?next=/from-query", "/from-body", "/from-query"},
		"body unsafe":        {"/auth/sso/idp/link", "https://evil.example/", "/"},
		"body under the API": {"/auth/sso/idp/link", "/auth/me", "/"},
		"empty body next":    {"/auth/sso/idp/link", "", "/"},
	} {
		got := finish(c.post(tc.path, map[string]string{"next": tc.next})).Header.Get("Location")
		if got != tc.want {
			t.Errorf("%s: redirect %q, want %q", name, got, tc.want)
		}
	}
	// Unlink so the next link can happen again is not needed: linking the same
	// identity twice is idempotent. A body that is not the expected JSON is refused.
	c.wantStatus(c.post("/auth/sso/idp/link", map[string]string{"nxt": "/x"}), http.StatusUnprocessableEntity, "validation_failed")
	c.wantStatus(c.do(http.MethodPost, "/auth/sso/idp/link", nil, withHeader("Content-Type", "text/plain")), http.StatusUnsupportedMediaType, "")
}

func TestSessionsListNamesTheProvider(t *testing.T) {
	t.Parallel()
	se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, nil)
	c := se.newClient()
	if r := se.flow(c, "/auth/sso/idp/start"); r.Header.Get("Location") != "/" {
		t.Fatalf("sign-in: %q", r.Header.Get("Location"))
	}
	stored, err := se.sessions.List(t.Context(), meUserID(t, c))
	if err != nil || len(stored) != 1 || stored[0].Provider != "idp" {
		t.Fatalf("stored sessions: %+v, %v (want the provider ID, not the issuer)", stored, err)
	}
	// A session of an earlier version holds the issuer URL.
	if _, _, err := se.sessions.Create(t.Context(), session.CreateInput{UserID: stored[0].UserID, Method: "oidc", Provider: se.idp.Issuer()}); err != nil {
		t.Fatal(err)
	}
	list := c.get("/auth/sessions")
	var raw []map[string]any
	if err := json.Unmarshal(list.Raw, &raw); err != nil || len(raw) != 2 {
		t.Fatalf("sessions: %s", list.Raw)
	}
	for _, s := range raw {
		if s["provider"] != "idp" || s["provider_label"] != "Example SSO" {
			t.Errorf("session = %v, want provider idp, label Example SSO", s)
		}
	}
}
