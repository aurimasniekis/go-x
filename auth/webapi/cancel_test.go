package webapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// cancelAfterStore cancels the request just after a change is stored, as a
// client that disconnects then would.
type cancelAfterStore struct {
	*webapitest.MemoryStore
	cancel context.CancelFunc
}

func (s cancelAfterStore) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	u, err := s.MemoryStore.CreateFederated(ctx, c)
	s.cancel()
	return u, err
}

func (s cancelAfterStore) UnlinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	err := s.MemoryStore.UnlinkIdentity(ctx, userID, issuer, subject)
	s.cancel()
	return err
}

// cancelOnRevoke cancels the request as a session is about to be revoked, as a
// client that disconnects then would.
type cancelOnRevoke struct {
	*session.MemoryStore
	cancel context.CancelFunc
}

func (s cancelOnRevoke) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	s.cancel()
	return s.MemoryStore.Revoke(ctx, digest, reason, at)
}

// ctxGrants loads grants as a database would: not for a canceled context.
type ctxGrants struct{ *grants }

func (g ctxGrants) LoadGrants(ctx context.Context) ([]rbac.Grant, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return g.grants.LoadGrants(ctx)
}

// serve runs one request of c's browser on the handler itself, so that ctx is
// the request's context.
func (c *client) serve(ctx context.Context, method, path string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequestWithContext(ctx, method, c.e.srv.URL+path, http.NoBody)
	for _, ck := range c.hc.Jar.Cookies(req.URL) {
		req.AddCookie(ck)
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", c.e.srv.URL)
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	rec := httptest.NewRecorder()
	c.e.srv.Config.Handler.ServeHTTP(rec, req)
	return rec
}

func TestLogoutEndsTheSessionWhenTheClientLeaves(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := newEnv(t, func(e *env, _ *[]webapi.Option) {
		var err error
		store := cancelOnRevoke{session.NewMemoryStore(), cancel}
		if e.sessions, err = session.NewManager(store, session.WithClock(e.now)); err != nil {
			t.Fatal(err)
		}
	})
	alice := e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")

	c.serve(ctx, http.MethodPost, "/auth/logout")

	if ctx.Err() == nil {
		t.Fatal("no session was revoked")
	}
	list, err := e.sessions.List(t.Context(), alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("sessions after the logout: %d, want none", len(list))
	}
}

func TestSSOSignUpReloadsGrantsWhenTheClientLeaves(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, func(e *env) {
		policy := rbac.Policy{
			Roles: map[rbac.Role][]rbac.Permission{"member": {permRead}},
			Order: []rbac.Role{"member"},
		}
		var err error
		if e.rbac, err = rbac.New(t.Context(), policy, ctxGrants{e.grants}); err != nil {
			t.Fatal(err)
		}
		e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return cancelAfterStore{e.users, cancel} }
	})
	c := se.newClient()
	start := c.get("/auth/sso/idp/start")
	c.wantStatus(start, http.StatusSeeOther, "")
	cb := se.idp.Authorize(t.Context(), start.Header.Get("Location"))
	c.serve(ctx, http.MethodGet, cb.RequestURI())

	if ctx.Err() == nil {
		t.Fatal("no account was created")
	}
	u, err := se.users.UserByIdentity(t.Context(), se.idp.Issuer(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := se.rbac.Permissions(u.ID, "app"); len(got) == 0 {
		t.Error("the new user has no permissions")
	}
}

func TestUnlinkEndsSessionsWhenTheClientLeaves(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	se := newSSOEnvWith(t, newIDP(t), nil, func(e *env) {
		e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return cancelAfterStore{e.users, cancel} }
	})
	alice := se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	ids := se.identityIDs(c)
	if len(ids) != 1 {
		t.Fatalf("identities: %v", ids)
	}
	other := se.newClient()
	se.flow(other, "/auth/sso/idp/start")
	if other.get("/auth/me").json()["authenticated"] != true {
		t.Fatal("no SSO session")
	}

	if rec := c.serve(ctx, http.MethodDelete, "/auth/identities/"+ids[0]); rec.Code != http.StatusNoContent {
		t.Errorf("unlink: %d %s", rec.Code, rec.Body)
	}
	list, err := se.sessions.List(t.Context(), alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("sessions after the unlink: %d, want the current one only", len(list))
	}
}
