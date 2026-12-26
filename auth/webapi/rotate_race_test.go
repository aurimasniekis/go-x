package webapi_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/session"
)

const newPasswordBody = `{"current_password":"` + goodPassword + `","new_password":"a brand new passphrase"}`

func changePasswordBody() map[string]string {
	return map[string]string{"current_password": goodPassword, "new_password": "a brand new passphrase"}
}

// The session ends while it is being changed: Rotate refuses, and the refusal
// is audited like one of the account check.
func TestRefusedRotationIsAudited(t *testing.T) {
	t.Parallel()
	type prepare func(re *raceEnv, c *client) func() resp
	for _, tc := range []struct {
		action  string
		prepare prepare
	}{
		{"mfa.verify", func(re *raceEnv, c *client) func() resp {
			secret, _ := c.enableTOTP()
			c.wantStatus(c.post("/auth/login", loginBody("alice", goodPassword)), http.StatusOK, "")
			return func() resp {
				return c.post("/auth/login/2fa", map[string]string{"code": re.totpCode(secret, 1)})
			}
		}},
		{"session.reauth", func(_ *raceEnv, c *client) func() resp {
			return func() resp { return c.post("/auth/reauth", map[string]string{"password": goodPassword}) }
		}},
		{"password.change", func(_ *raceEnv, c *client) func() resp {
			return func() resp { return c.post("/auth/password", changePasswordBody()) }
		}},
		{"mfa.enable_session", func(re *raceEnv, c *client) func() resp {
			secret, err := otp.DecodeSecret(c.postEmpty("/auth/2fa/enroll").str("secret"))
			if err != nil {
				re.t.Fatal(err)
			}
			return func() resp {
				return c.post("/auth/2fa/confirm", map[string]string{"code": re.totpCode(secret, 0)})
			}
		}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login("alice")
			call := tc.prepare(re, c)
			re.ss.beforeRotateRevoke.set(func() { re.endSessions(u.ID) })
			re.refused(c, call(), u.ID, http.StatusUnauthorized, "unauthenticated")
			if got := re.actions(); !slices.Contains(got, tc.action+":failure") {
				t.Errorf("audit: %v", got)
			}
		})
	}
}

// All sessions are ended just after a rotation revoked the old one: the new
// one is already stored, so it is ended with them.
func TestSessionsEndedDuringARotationStayEnded(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	ended := false
	re.ss.afterRotateRevoke.set(func() { ended = true; re.endSessions(u.ID) })
	c.post("/auth/reauth", map[string]string{"password": goodPassword})
	if !ended {
		t.Fatal("the session was not rotated")
	}
	if n := re.live(u.ID); n != 0 {
		t.Errorf("%d sessions left, want 0", n)
	}
}

func TestRefusedSSOReauthRotationRedirects(t *testing.T) {
	t.Parallel()
	re, se := newSSORaceEnv(t)
	c := re.newClient()
	se.flow(c, "/auth/sso/idp/start")
	id := signedInID(c)
	re.ss.beforeRotateRevoke.set(func() { re.endSessions(id) })
	r := se.flow(c, "/auth/sso/idp/start?reauth=1")
	re.refused(c, r, id, http.StatusSeeOther, "")
	if got := r.Header.Get("Location"); got != "/login?sso_error=failed" {
		t.Errorf("location = %q", got)
	}
	if got := re.actions(); !slices.Contains(got, "session.reauth:failure") {
		t.Errorf("audit: %v", got)
	}
}

// The new password is stored, then ending or rotating the sessions fails: no
// session survives, not even the one that asked.
func TestPasswordChangeEndsAllSessionsWhenItCannotFinish(t *testing.T) {
	t.Parallel()
	down := errors.New("db down")
	for _, tc := range []struct {
		name string
		arm  func(re *raceEnv)
	}{
		{"the old session cannot be revoked", func(re *raceEnv) {
			re.ss.beforeRotateRevoke.set(func() {
				re.ss.mu.Lock()
				defer re.ss.mu.Unlock()
				re.ss.failRevoke = down
			})
		}},
		{"the new session cannot be stored", func(re *raceEnv) {
			re.ss.mu.Lock()
			defer re.ss.mu.Unlock()
			re.ss.errCreate = down
		}},
		{"the other sessions cannot be ended", func(re *raceEnv) {
			re.ss.mu.Lock()
			defer re.ss.mu.Unlock()
			re.ss.errRevokeUser = down
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			other, c := re.newClient(), re.newClient()
			other.login("alice")
			c.login("alice")
			tc.arm(re)
			r := c.post("/auth/password", changePasswordBody())
			re.refused(c, r, u.ID, http.StatusInternalServerError, "internal_error")
		})
	}
}

func TestPasswordChangeEndsSessionsAfterTheClientLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arm  func(re *raceEnv, cancel func())
		// left is how many sessions the change may keep.
		left int
	}{
		{"after the password was stored", func(re *raceEnv, cancel func()) { re.store.afterReplace.set(cancel) }, 0},
		{"during the rotation", func(re *raceEnv, cancel func()) { re.ss.beforeRotateRevoke.set(cancel) }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			other, c := re.newClient(), re.newClient()
			other.login("alice")
			c.login("alice")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			left := false
			tc.arm(re, func() { left = true; cancel() })
			header := http.Header{}
			header.Set("Cookie", "session="+c.cookieValue("session"))
			header.Set("X-CSRF-Token", c.csrf)
			if code := re.post(ctx, "/auth/password", newPasswordBody, header); code == http.StatusOK {
				t.Errorf("status %d", code)
			}
			if !left {
				t.Error("the client never left")
			}
			if n := re.live(u.ID); n != tc.left {
				t.Errorf("%d sessions left, want %d", n, tc.left)
			}
		})
	}
}

// Someone else who holds the session's token rotates it just before the
// password change does: theirs does not survive the change.
func TestPasswordChangeEndsASessionRotatedBySomeoneElse(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	stolen := c.cookieValue("session")
	var taken string
	re.ss.beforeRotateRevoke.set(func() {
		var err error
		if taken, _, err = re.sessions.Rotate(context.Background(), stolen, session.RotateInput{}); err != nil {
			t.Error(err)
		}
	})
	r := c.post("/auth/password", changePasswordBody())
	re.refused(c, r, u.ID, http.StatusUnauthorized, "unauthenticated")
	if _, err := re.sessions.Validate(context.Background(), taken); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("the other session: %v", err)
	}
}

// The request fails with its own error when ending the sessions fails too.
func TestPasswordChangeKeepsItsErrorWhenSessionsCannotBeEnded(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	re.ss.beforeRotateRevoke.set(func() {
		re.ss.mu.Lock()
		defer re.ss.mu.Unlock()
		re.ss.failRevoke, re.ss.errRevokeUser = errors.New("db down"), errors.New("db down")
	})
	c.wantStatus(c.post("/auth/password", changePasswordBody()), http.StatusInternalServerError, "internal_error")
}
