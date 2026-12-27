package webapi_test

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/webapi"
)

// failingLinker wraps a store that implements [webapi.IdentityLinker] and
// fails the methods that are switched on.
type failingLinker struct {
	webapi.UserStore
	l                           webapi.IdentityLinker
	link, unlink, list, lastErr atomic.Bool
}

func (f *failingLinker) LinkIdentity(ctx context.Context, u, iss, sub string) error {
	if f.link.Load() {
		return errInjected
	}
	return f.l.LinkIdentity(ctx, u, iss, sub)
}

func (f *failingLinker) UnlinkIdentity(ctx context.Context, u, iss, sub string) error {
	switch {
	case f.lastErr.Load():
		return webapi.ErrLastSignInMethod // another request got there first
	case f.unlink.Load():
		return errInjected
	}
	return f.l.UnlinkIdentity(ctx, u, iss, sub)
}

func (f *failingLinker) Identities(ctx context.Context, u string) ([]webapi.Identity, error) {
	if f.list.Load() {
		return nil, errInjected
	}
	return f.l.Identities(ctx, u)
}

func newFailingLinkerEnv(t *testing.T) (*ssoEnv, *failingLinker) {
	t.Helper()
	f := &failingLinker{}
	se := newSSOEnvWith(t, newIDP(t), nil, func(e *env) {
		e.wrapUsers = func(u webapi.UserStore) webapi.UserStore {
			f.UserStore, f.l = u, u.(webapi.IdentityLinker) //nolint:errcheck // a test: the memory store implements it
			return f
		}
	})
	se.addUser("alice", "member")
	return se, f
}

func TestIdentityStoreFailures(t *testing.T) {
	t.Parallel()
	se, f := newFailingLinkerEnv(t)
	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	ids := se.identityIDs(c)

	f.list.Store(true)
	c.wantStatus(c.get("/auth/identities"), http.StatusInternalServerError, "internal_error")
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusInternalServerError, "internal_error")
	// /me does not fail for it: the count is just missing.
	if r := c.get("/auth/me"); r.Status != http.StatusOK || r.json()["identities"] != float64(0) {
		t.Errorf("/me with a failing list: %d %s", r.Status, r.Raw)
	}
	f.list.Store(false)

	f.unlink.Store(true)
	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusInternalServerError, "internal_error")
	f.unlink.Store(false)

	f.link.Store(true)
	start := c.postEmpty("/auth/sso/idp/link")
	cb := se.idp.Authorize(t.Context(), start.str("url"))
	if r := c.get(cb.RequestURI()); r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/login?sso_error=failed" {
		t.Errorf("link with a failing store: %d %s", r.Status, r.Raw)
	}
	if len(se.identityIDs(c)) != 1 {
		t.Error("identities changed")
	}
}

// A store that refuses the unlink (a concurrent request removed the other
// identity first) gets the same answer as the API's own check.
func TestUnlinkRefusedByTheStore(t *testing.T) {
	t.Parallel()
	se, f := newFailingLinkerEnv(t)
	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	f.lastErr.Store(true)
	c.wantStatus(c.delete("/auth/identities/"+se.identityIDs(c)[0]), http.StatusConflict, "conflict")
	if !slices.Contains(se.actions(), "identity.unlink:denied") {
		t.Errorf("audit: %v", se.actions())
	}
}

// A flow started in one session of the user does not complete in another:
// signing in again replaces the session.
func TestLinkFlowDiesWithItsSession(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	start := c.postEmpty("/auth/sso/idp/link")
	cb := se.idp.Authorize(t.Context(), start.str("url"))
	c.login("alice")
	r := c.get(cb.RequestURI())
	if r.Header.Get("Location") != "/login?sso_error=failed" {
		t.Errorf("callback in another session: %d %q", r.Status, r.Header.Get("Location"))
	}
	if len(se.identityIDs(c)) != 0 {
		t.Error("the identity was linked")
	}
}
