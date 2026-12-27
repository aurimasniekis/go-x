package webapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// held posts body to path, sending it only after the request was
// authenticated and meanwhile has run.
func (re *raceEnv) held(c *client, path string, body any, meanwhile func()) resp {
	re.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		re.t.Fatal(err)
	}
	read := make(chan struct{})
	re.store.afterByID.set(func() { close(read) })
	pr, pw := io.Pipe()
	go func() {
		<-read
		meanwhile()
		_, _ = pw.Write(b)
		_ = pw.Close()
	}()
	return c.do(http.MethodPost, path, nil, func(r *http.Request) {
		r.Body, r.GetBody, r.ContentLength = pr, nil, -1
		r.Header.Set("Content-Type", "application/json")
	})
}

// resetTwoFactor is a service's two-factor reset: the account first, its
// sessions second.
func (re *raceEnv) resetTwoFactor(id string) {
	re.t.Helper()
	if err := re.users.DisableTOTP(context.Background(), id); err != nil {
		re.t.Error(err)
	}
	re.endSessions(id)
}

func (re *raceEnv) wantAudit(entry string) {
	re.t.Helper()
	if got := re.actions(); !slices.Contains(got, entry) {
		re.t.Errorf("audit: %v, want %s", got, entry)
	}
}

func TestPasswordChangeChecksTheSessionAgainAfterTheBody(t *testing.T) {
	t.Parallel()
	const fresh = "a brand new passphrase"
	re, se := newSSORaceEnv(t)
	c := re.newClient()
	se.flow(c, "/auth/sso/idp/start")
	c.get("/auth/me")
	id := signedInID(c)
	c.enableTOTP()
	u, _ := re.users.User(id)
	if u.PasswordHash != "" {
		t.Fatal("the account has a password")
	}

	r := re.held(c, "/auth/password", map[string]string{"new_password": fresh}, func() { re.resetTwoFactor(id) })

	re.refused(c, r, id, http.StatusUnauthorized, "unauthenticated")
	re.wantAudit("password.change:failure")
	now, _ := re.users.User(id)
	if now.PasswordHash != "" {
		t.Error("a password was stored")
	}
	next := re.newClient()
	next.wantStatus(next.post("/auth/login", loginBody(u.Username, fresh)), http.StatusUnauthorized, "invalid_credentials")
}

// enroll starts an enrollment and returns the body that confirms it.
func (re *raceEnv) enroll(c *client) map[string]string {
	re.t.Helper()
	secret, err := otp.DecodeSecret(c.postEmpty("/auth/2fa/enroll").str("secret"))
	if err != nil {
		re.t.Fatal(err)
	}
	return map[string]string{"code": re.totpCode(secret, 0)}
}

func TestConfirmTOTPChecksTheSessionAgainAfterTheBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reset func(re *raceEnv, id string)
	}{
		{"two-factor reset", (*raceEnv).resetTwoFactor},
		{"password reset", func(re *raceEnv, id string) { re.reset(id, re.newHash("an entirely different one")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login("alice")
			body := re.enroll(c)

			r := re.held(c, "/auth/2fa/confirm", body, func() { tc.reset(re, u.ID) })

			re.refused(c, r, u.ID, http.StatusUnauthorized, "unauthenticated")
			re.wantAudit("mfa.enroll_confirm:failure")
			if now, _ := re.users.User(u.ID); now.TOTPEnabled {
				t.Error("two-factor was turned on")
			}
		})
	}
}

// change is one request that changes the account.
type change struct {
	name, action string
	// prepare signs c in as far as the request needs and returns the request
	// and a check that nothing was stored.
	prepare func(re *raceEnv, c *client, u webapi.User) (call func() resp, unchanged func() bool)
}

func changes() []change {
	sameUser := func(re *raceEnv, u webapi.User) func() bool {
		before, _ := re.users.User(u.ID)
		return func() bool {
			now, _ := re.users.User(u.ID)
			return now.PasswordHash == before.PasswordHash && now.TOTPEnabled == before.TOTPEnabled &&
				bytes.Equal(now.TOTPSecret, before.TOTPSecret)
		}
	}
	recoveryCodes := func(re *raceEnv, u webapi.User) func() bool {
		same := sameUser(re, u)
		before, err := re.users.UnusedRecoveryCodes(context.Background(), u.ID)
		if err != nil {
			re.t.Fatal(err)
		}
		return func() bool {
			now, err := re.users.UnusedRecoveryCodes(context.Background(), u.ID)
			return err == nil && same() && slices.EqualFunc(before, now, func(a, b webapi.RecoveryCode) bool {
				return bytes.Equal(a.Digest, b.Digest)
			})
		}
	}
	return []change{
		{"password change", "password.change", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			return func() resp { return c.post("/auth/password", changePasswordBody()) }, sameUser(re, u)
		}},
		{"enroll", "mfa.enroll_begin", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			re.enroll(c)
			return func() resp { return c.postEmpty("/auth/2fa/enroll") }, sameUser(re, u)
		}},
		{"confirm", "mfa.enroll_confirm", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			body := re.enroll(c)
			return func() resp { return c.post("/auth/2fa/confirm", body) }, sameUser(re, u)
		}},
		{"disable", "mfa.disable", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			c.enableTOTP()
			return func() resp { return c.postEmpty("/auth/2fa/disable") }, sameUser(re, u)
		}},
		{"recovery codes", "mfa.recovery_codes_regenerate", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			c.enableTOTP()
			return func() resp { return c.postEmpty("/auth/2fa/recovery-codes") }, recoveryCodes(re, u)
		}},
		{"revoke token", "token.revoke", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			tid := c.post("/auth/tokens", map[string]any{"name": "ci"}).str("id")
			return func() resp { return c.delete("/auth/tokens/" + tid) }, func() bool {
				rec, err := re.tokens.Get(context.Background(), tid)
				return err == nil && rec.Active(re.now())
			}
		}},
		{"end other sessions", "session.revoke_others", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			c.login(u.Username)
			re.newClient().login(u.Username)
			return func() resp { return c.postEmpty("/auth/logout/others") }, func() bool { return re.live(u.ID) > 0 }
		}},
		{"end a session", "session.revoke", func(re *raceEnv, c *client, u webapi.User) (func() resp, func() bool) {
			other := re.newClient()
			other.login(u.Username)
			list, err := re.sessions.List(context.Background(), u.ID)
			if err != nil || len(list) != 1 {
				re.t.Fatal(len(list), err)
			}
			target := list[0].ID
			c.login(u.Username)
			return func() resp { return c.delete("/auth/sessions/" + target) }, func() bool {
				now, err := re.sessions.List(context.Background(), u.ID)
				if err != nil {
					return false
				}
				for i := range now {
					if now[i].ID == target {
						return true
					}
				}
				return false
			}
		}},
	}
}

func TestAccountChangeChecksTheSessionAgain(t *testing.T) {
	t.Parallel()
	down := errors.New("db down")
	cases := []struct {
		name string
		// meanwhile runs once the request was authenticated.
		meanwhile func(re *raceEnv, c *client, id string)
		status    int
		code      string
	}{
		{"session ended", func(re *raceEnv, c *client, _ string) {
			if err := re.sessions.Revoke(context.Background(), c.cookieValue("session"), "admin"); err != nil {
				re.t.Error(err)
			}
		}, http.StatusUnauthorized, "unauthenticated"},
		{"account disabled", func(re *raceEnv, _ *client, id string) { re.store.disable(id) }, http.StatusUnauthorized, "unauthenticated"},
		{"session read fails", func(re *raceEnv, _ *client, _ string) {
			re.ss.mu.Lock()
			defer re.ss.mu.Unlock()
			re.ss.failLookup = down
		}, http.StatusInternalServerError, "internal_error"},
		{"account read fails", func(re *raceEnv, _ *client, _ string) { re.store.fail(down, nil) }, http.StatusInternalServerError, "internal_error"},
	}
	for _, ch := range changes() {
		for _, tc := range cases {
			t.Run(ch.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				re := newRaceEnv(t)
				u := re.addUser("alice", "member")
				c := re.newClient()
				call, unchanged := ch.prepare(re, c, u)
				re.store.afterByID.set(func() { tc.meanwhile(re, c, u.ID) })

				c.wantStatus(call(), tc.status, tc.code)

				if !unchanged() {
					t.Error("the change was stored")
				}
				if tc.status == http.StatusUnauthorized {
					re.wantAudit(ch.action + ":failure")
				}
			})
		}
	}
}

func TestUnlinkChecksTheSessionAgain(t *testing.T) {
	t.Parallel()
	le := newLinkEnv(t)
	le.c.wantStatus(le.link(nil), http.StatusSeeOther, "")
	list := le.c.get("/auth/identities").list("identities")
	if len(list) != 1 {
		t.Fatal(list)
	}
	ident, _ := list[0].(map[string]any)
	path, _ := ident["id"].(string)
	le.store.afterByID.set(func() { le.endSessions(le.id) })

	r := le.c.delete("/auth/identities/" + path)

	le.c.wantStatus(r, http.StatusUnauthorized, "unauthenticated")
	if n := le.linked(); n != 1 {
		t.Errorf("%d identities linked, want 1", n)
	}
	le.wantAudit("identity.unlink:failure")
}
