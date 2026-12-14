package webapi_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/rbac"
)

func bearer(tok string) reqOpt { return withHeader("Authorization", "Bearer "+tok) }

func TestTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")

	// Validation.
	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": ""}), http.StatusUnprocessableEntity, "validation_failed")
	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "x", "expires_in": -5}), http.StatusUnprocessableEntity, "validation_failed")
	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "x", "permissions": []rbac.Permission{{Object: "", Action: "read"}}}), http.StatusUnprocessableEntity, "validation_failed")

	// Scope is capped by what the owner holds: a member asking for
	// everything gets what members hold, and a permission it lacks is refused.
	r := c.post("/auth/tokens", map[string]any{"name": "ci", "permissions": []rbac.Permission{{Object: "*", Action: "*"}}})
	c.wantStatus(r, http.StatusCreated, "")
	raw := r.str("token")
	if !strings.HasPrefix(raw, "tapp_at_") {
		t.Fatalf("token = %q", raw)
	}
	granted := r.list("permissions")
	if len(granted) != 2 {
		t.Errorf("granted %v, want the member's two permissions", granted)
	}
	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "x", "permissions": []rbac.Permission{permUsers}}), http.StatusForbidden, "forbidden")
	// A narrower request stays narrow.
	r = c.post("/auth/tokens", map[string]any{"name": "ro", "permissions": []rbac.Permission{permRead}, "expires_in": 3600})
	c.wantStatus(r, http.StatusCreated, "")
	roRaw, roID := r.str("token"), r.str("id")
	if g := r.list("permissions"); len(g) != 1 {
		t.Errorf("granted %v", g)
	}
	if r.json()["expires_at"] == nil {
		t.Error("no expiry")
	}

	// The raw value appears in no list.
	list := c.get("/auth/tokens")
	c.wantStatus(list, http.StatusOK, "")
	if strings.Contains(string(list.Raw), raw) || strings.Contains(string(list.Raw), roRaw) {
		t.Fatal("a token listing contains a raw token")
	}
	var infos []map[string]any
	if err := jsonUnmarshal(list.Raw, &infos); err != nil || len(infos) != 2 || infos[0]["hint"] == "" {
		t.Fatalf("list: %s", list.Raw)
	}

	// Authenticate with the bearer chain from a client with no cookies, no
	// origin and no CSRF token.
	api := e.newClient()
	api.noOrigin = true
	r = api.do(http.MethodGet, "/api/whoami", nil, bearer(raw))
	api.wantStatus(r, http.StatusOK, "")
	if r.json()["token"] != true || r.json()["user_id"] != "id-alice" {
		t.Errorf("whoami: %s", r.Raw)
	}
	api.wantStatus(api.do(http.MethodPost, "/api/write", nil, bearer(raw)), http.StatusOK, "")
	// The read-only token may read but not write.
	api.wantStatus(api.do(http.MethodGet, "/api/whoami", nil, bearer(roRaw)), http.StatusOK, "")
	api.wantStatus(api.do(http.MethodPost, "/api/write", nil, bearer(roRaw)), http.StatusForbidden, "forbidden")
	// No header, garbage, and wrong scheme are all "unauthenticated".
	api.wantStatus(api.get("/api/whoami"), http.StatusUnauthorized, "unauthenticated")
	bad := api.do(http.MethodGet, "/api/whoami", nil, bearer("tapp_at_"+strings.Repeat("x", 43)))
	api.wantStatus(bad, http.StatusUnauthorized, "unauthenticated")
	if got := bad.Header.Get("WWW-Authenticate"); !strings.Contains(got, "invalid_token") {
		t.Errorf("WWW-Authenticate = %q", got)
	}
	// A token is not a way into the cookie-only account endpoints, and a
	// token principal cannot step up.
	api.wantStatus(api.do(http.MethodGet, "/auth/tokens", nil, bearer(raw)), http.StatusUnauthorized, "unauthenticated")

	// Revoking one token leaves the other.
	c.wantStatus(c.delete("/auth/tokens/"+roID), http.StatusNoContent, "")
	api.wantStatus(api.do(http.MethodGet, "/api/whoami", nil, bearer(roRaw)), http.StatusUnauthorized, "unauthenticated")
	api.wantStatus(api.do(http.MethodGet, "/api/whoami", nil, bearer(raw)), http.StatusOK, "")
	c.wantStatus(c.delete("/auth/tokens/"+roID+"x"), http.StatusNotFound, "not_found")

	for _, want := range []string{"token.issue:success", "token.issue:denied", "token.revoke:success"} {
		if !slices.Contains(e.actions(), want) {
			t.Errorf("audit lacks %s: %v", want, e.actions())
		}
	}
	// No event contains a raw token.
	events := e.sink.Events()
	for i := range events {
		if b, _ := jsonMarshal(events[i]); strings.Contains(string(b), raw) {
			t.Fatalf("audit event contains a raw token: %s", b)
		}
	}
}

func TestTokenOwnership(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	e.addUser("bob", "member")
	a, b := e.newClient(), e.newClient()
	a.login("alice")
	b.login("bob")
	r := a.post("/auth/tokens", map[string]any{"name": "mine"})
	a.wantStatus(r, http.StatusCreated, "")
	id := r.str("id")
	// Bob cannot see or revoke it.
	b.wantStatus(b.delete("/auth/tokens/"+id), http.StatusNotFound, "not_found")
	if l := b.get("/auth/tokens"); strings.Contains(string(l.Raw), id) {
		t.Error("bob lists alice's token")
	}
}

func TestTokenFollowsOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	u := e.addUser("alice", "admin")
	c := e.newClient()
	c.login("alice")
	r := c.post("/auth/tokens", map[string]any{"name": "all", "permissions": []rbac.Permission{permRead, permUsers}})
	c.wantStatus(r, http.StatusCreated, "")
	raw := r.str("token")
	api := e.newClient()
	api.noOrigin = true
	if got := api.do(http.MethodGet, "/api/whoami", nil, bearer(raw)); len(got.list("permissions")) != 2 {
		t.Fatalf("admin token: %s", got.Raw)
	}
	// The owner is demoted: the token loses what the owner lost.
	e.grants.clear()
	e.grants.set(u.ID, "member")
	if err := e.rbac.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := api.do(http.MethodGet, "/api/whoami", nil, bearer(raw)); len(got.list("permissions")) != 1 {
		t.Fatalf("demoted token: %s", got.Raw)
	}
	// The owner loses every permission: no principal with permissions.
	e.grants.clear()
	if err := e.rbac.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.wantStatus(api.do(http.MethodGet, "/api/whoami", nil, bearer(raw)), http.StatusForbidden, "forbidden")
}

func TestBearerChainIgnoresCookies(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	// The browser holds a valid session cookie; the bearer route still
	// wants a token, and the cookie chain does not take tokens.
	c.wantStatus(c.get("/api/whoami"), http.StatusUnauthorized, "unauthenticated")
	r := c.post("/auth/tokens", map[string]any{"name": "ci"})
	raw := r.str("token")
	c.wantStatus(c.do(http.MethodGet, "/app/users", nil, bearer(raw)), http.StatusForbidden, "forbidden")
	// A bearer request with a cookie client but a bad token fails despite the cookie.
	c.wantStatus(c.do(http.MethodGet, "/api/whoami", nil, bearer("tapp_at_"+strings.Repeat("y", 43))), http.StatusUnauthorized, "unauthenticated")
}
