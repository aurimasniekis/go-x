package webapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// issueToken signs the client in as name and returns a new API token and its ID.
func issueToken(c *client, name string) (raw, id string) {
	c.t.Helper()
	c.login(name)
	r := c.post("/auth/tokens", webapi.IssueTokenRequest{Name: "t"})
	c.wantStatus(r, http.StatusCreated, "")
	return r.str("token"), r.str("id")
}

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	browser := e.newClient()
	raw, _ := issueToken(browser, "alice")

	// bare sends no cookie, Origin or CSRF token.
	bare := func() *client { c := e.newClient(); c.noOrigin = true; return c }
	auth := func(v string) reqOpt { return withHeader("Authorization", v) }
	noCSRF := func(r *http.Request) { r.Header.Del("X-CSRF-Token") }
	addAuth := func(v string) reqOpt { return func(r *http.Request) { r.Header.Add("Authorization", v) } }
	tests := []struct {
		name   string
		c      *client
		method string
		opts   []reqOpt
		status int
		code   string
		token  bool
	}{
		{"cookie read", browser, http.MethodGet, nil, http.StatusOK, "", false},
		{"cookie write with CSRF", browser, http.MethodPost, nil, http.StatusOK, "", false},
		{"cookie write without CSRF", browser, http.MethodPost, []reqOpt{noCSRF}, http.StatusForbidden, "csrf_failed", false},
		{"cookie cross-origin write", browser, http.MethodPost, []reqOpt{withHeader("Origin", "https://evil.example")}, http.StatusForbidden, "csrf_failed", false},
		{"other scheme takes the cookie", browser, http.MethodGet, []reqOpt{auth("Basic Zm9vOmJhcg==")}, http.StatusOK, "", false},
		{"bearer read", bare(), http.MethodGet, []reqOpt{auth("Bearer " + raw)}, http.StatusOK, "", true},
		{"bearer write needs no CSRF", bare(), http.MethodPost, []reqOpt{auth("bearer " + raw)}, http.StatusOK, "", true},
		{"cookie and bad bearer", browser, http.MethodGet, []reqOpt{auth("Bearer nonsense")}, http.StatusUnauthorized, "unauthenticated", false},
		{"cookie and empty bearer", browser, http.MethodGet, []reqOpt{auth("Bearer")}, http.StatusUnauthorized, "unauthenticated", false},
		{"cookie and tab bearer", browser, http.MethodGet, []reqOpt{auth("Bearer\t" + raw)}, http.StatusUnauthorized, "unauthenticated", false},
		{"cookie, other scheme, then bad bearer", browser, http.MethodGet, []reqOpt{auth("Basic Zm9vOmJhcg=="), addAuth("Bearer nonsense")}, http.StatusUnauthorized, "unauthenticated", false},
		{"cookie, other scheme, then good bearer", browser, http.MethodGet, []reqOpt{auth("Basic Zm9vOmJhcg=="), addAuth("Bearer " + raw)}, http.StatusUnauthorized, "unauthenticated", false},
		{"bearer then other scheme", bare(), http.MethodGet, []reqOpt{auth("Bearer " + raw), addAuth("Basic Zm9vOmJhcg==")}, http.StatusOK, "", true},
		{"anonymous", bare(), http.MethodGet, nil, http.StatusUnauthorized, "unauthenticated", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel() // the responses carry no token, so the clients are only read
			r := tt.c.do(tt.method, "/api/both", nil, tt.opts...)
			if r.Status != tt.status || (tt.code != "" && r.code() != tt.code) {
				t.Fatalf("got %d %s, want %d %q", r.Status, r.Raw, tt.status, tt.code)
			}
			if tt.status == http.StatusOK && r.json()["token"] != tt.token {
				t.Errorf("token principal = %v, want %v", r.json()["token"], tt.token)
			}
			if tt.name == "cookie and bad bearer" && r.Header.Get("WWW-Authenticate") == "" {
				t.Error("no WWW-Authenticate")
			}
		})
	}
}

type actorCase struct {
	name, chain, cookie, bearer string
	want                        audit.Actor
}

func TestAuditActorOnRequestContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	alice := e.addUser("alice", "member")
	browser := e.newClient()
	raw, tokenID := issueToken(browser, "alice")
	sessions, err := e.sessions.List(t.Context(), alice.ID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions: %v %v", sessions, err)
	}
	// A second user with a session still waiting for its second factor.
	e.addUser("bob", "member")
	limited := e.newClient()
	limited.login("bob")
	limited.enableTOTP()
	limited.postEmpty("/auth/logout")
	limited.csrf = ""
	limited.login("bob")

	cookie := func(c *client) string { return "session=" + c.cookieValue("session") }
	session := audit.Actor{Kind: audit.KindUser, ID: alice.ID, Name: "alice", Via: "session", Run: sessions[0].ID}
	tokenActor := audit.Actor{Kind: audit.KindUser, ID: alice.ID, Name: "alice", Via: "token", Run: tokenID}
	chains := map[string]func(http.Handler) http.Handler{"browser": e.api.Browser(), "bearer": e.api.Bearer(), "authenticate": e.api.Authenticate()}
	tests := []actorCase{
		{"browser session", "browser", cookie(browser), "", session},
		{"browser anonymous", "browser", "", "", audit.Actor{}},
		{"browser limited", "browser", cookie(limited), "", audit.Actor{}},
		{"bearer token", "bearer", "", raw, tokenActor},
		{"bearer anonymous", "bearer", "", "", audit.Actor{}},
		{"authenticate session", "authenticate", cookie(browser), "", session},
		{"authenticate token", "authenticate", cookie(browser), raw, tokenActor},
		{"authenticate anonymous", "authenticate", "", "", audit.Actor{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var (
				actor audit.Actor
				has   bool
				meta  audit.Meta
			)
			record := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				actor, has = audit.ActorFrom(r.Context())
				meta = audit.MetaFrom(r.Context())
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
			req.Header.Set("User-Agent", "agent/1")
			if tt.cookie != "" {
				req.Header.Set("Cookie", tt.cookie)
			}
			if tt.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tt.bearer)
			}
			chains[tt.chain](record).ServeHTTP(httptest.NewRecorder(), req)
			if actor != tt.want || has != (tt.want != audit.Actor{}) {
				t.Errorf("actor = %+v (%v), want %+v", actor, has, tt.want)
			}
			if meta.Via != "http" || meta.UserAgent != "agent/1" || meta.IP.String() != "192.0.2.1" {
				t.Errorf("meta = %+v", meta)
			}
			if j, _ := json.Marshal(actor); tt.bearer != "" && slices.Contains([]string{actor.Run, actor.ID, actor.Name}, tt.bearer) {
				t.Errorf("actor holds the raw token: %s", j)
			}
		})
	}
}

// The API's own events keep the channel and session of the actor.
func TestAuditEventsKeepSessionActor(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	alice := e.addUser("alice", "member")
	browser := e.newClient()
	browser.login("alice")
	sessions, err := e.sessions.List(t.Context(), alice.ID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions: %v %v", sessions, err)
	}
	session := audit.Actor{Kind: audit.KindUser, ID: alice.ID, Name: "alice", Via: "session", Run: sessions[0].ID}
	browser.wantStatus(browser.postEmpty("/auth/logout"), http.StatusNoContent, "")
	evs := e.sink.Events()
	for _, ev := range slices.Backward(evs) {
		if ev.Action == "logout" && ev.Actor.ID == alice.ID {
			if ev.Actor != session {
				t.Errorf("logout actor = %+v, want %+v", ev.Actor, session)
			}
			return
		}
	}
	t.Error("no logout event")
}

type refusingStore struct{ webapi.UserStore }

func (refusingStore) CreateFederated(context.Context, oidc.Claims) (webapi.User, error) {
	return webapi.User{}, fmt.Errorf("no more seats: %w", webapi.ErrNotAllowed)
}

type failingStore struct{ webapi.UserStore }

func (failingStore) CreateFederated(context.Context, oidc.Claims) (webapi.User, error) {
	return webapi.User{}, errors.New("database down")
}

func TestCreateFederatedNotAllowed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		wrap   func(webapi.UserStore) webapi.UserStore
		status int
		to     string
	}{
		{"not allowed", func(s webapi.UserStore) webapi.UserStore { return refusingStore{s} }, http.StatusSeeOther, "/login?sso_error=not_allowed"},
		{"other error", func(s webapi.UserStore) webapi.UserStore { return failingStore{s} }, http.StatusSeeOther, "/login?sso_error=failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, func(e *env) { e.wrapUsers = tt.wrap })
			c := se.newClient()
			r := se.flow(c, "/auth/sso/idp/start")
			if r.Status != tt.status || r.Header.Get("Location") != tt.to {
				t.Fatalf("callback: %d %q %s", r.Status, r.Header.Get("Location"), r.Raw)
			}
			if c.cookieValue("session") != "" {
				t.Error("a session was created")
			}
			if tt.name == "not allowed" && !slices.Contains(se.actions(), "login:denied") {
				t.Errorf("audit: %v", se.actions())
			}
		})
	}
}
