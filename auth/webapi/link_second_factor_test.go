package webapi_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// startLink starts a link and returns the callback the provider sends the
// browser to.
func (se *ssoEnv) startLink(c *client) string {
	se.t.Helper()
	r := c.postEmpty("/auth/sso/idp/link")
	c.wantStatus(r, http.StatusOK, "")
	return se.idp.Authorize(se.t.Context(), r.str("url")).RequestURI()
}

// wantLink finishes a link and requires it to succeed, or to be refused with
// reason and to store nothing.
func (se *ssoEnv) wantLink(c *client, callback, reason string) {
	se.t.Helper()
	location, linked, entry := "/", true, "success "
	if reason != "" {
		location, linked, entry = "/login?sso_error=failed", false, "failure "+reason
	}
	res := c.get(callback)
	if got := res.Header.Get("Location"); res.Status != http.StatusSeeOther || got != location {
		se.t.Errorf("finish: %d %q, want %q", res.Status, got, location)
	}
	if _, err := se.users.UserByIdentity(se.t.Context(), se.idp.Issuer(), "user-1"); (err == nil) != linked {
		se.t.Errorf("linked = %v, want %v", err == nil, linked)
	}
	var got []string
	events := se.sink.Events()
	for i := range events {
		if events[i].Action == "identity.link" {
			got = append(got, string(events[i].Outcome)+" "+events[i].Reason)
		}
	}
	if !slices.Equal(got, []string{entry}) {
		se.t.Errorf("identity.link audit = %q, want %q", got, entry)
	}
	if reason == "" && !slices.Contains(se.actions(), "identity.link:"+string(audit.OutcomeSuccess)) {
		se.t.Error("no success audit")
	}
}

// Finishing a link needs the second factor when the account has it on.
func TestLinkFinishNeedsSecondFactor(t *testing.T) {
	t.Parallel()
	newLinkEnv := func(t *testing.T) (*ssoEnv, *client) {
		t.Helper()
		se := newSSOEnv(t, nil)
		se.addUser("alice", "member")
		c := se.newClient()
		c.login("alice")
		return se, c
	}

	t.Run("two-factor off", func(t *testing.T) {
		t.Parallel()
		se, c := newLinkEnv(t)
		se.wantLink(c, se.startLink(c), "")
	})
	t.Run("two-factor turned on in another session", func(t *testing.T) {
		t.Parallel()
		se, c := newLinkEnv(t)
		callback := se.startLink(c)
		other := se.newClient()
		other.login("alice")
		other.enableTOTP()

		se.wantLink(c, callback, "account_changed")
	})
	t.Run("second factor passed, step-up window over at the finish", func(t *testing.T) {
		t.Parallel()
		se, c := newLinkEnv(t)
		c.enableTOTP()
		callback := se.startLink(c)
		se.advance(10 * time.Minute)
		c.wantStatus(c.postEmpty("/auth/sso/idp/link"), http.StatusUnauthorized, "reauth_required")

		se.wantLink(c, callback, "")
	})
	// Turning two-factor on rotates the session, and a flow belongs to the
	// session that started it.
	t.Run("two-factor turned on in the same session", func(t *testing.T) {
		t.Parallel()
		se, c := newLinkEnv(t)
		callback := se.startLink(c)
		c.enableTOTP()

		se.wantLink(c, callback, "session_mismatch")
	})
}
