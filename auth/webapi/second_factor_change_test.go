package webapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

// turnOnTwoFactor turns two-factor on for id directly in the store.
func (re *raceEnv) turnOnTwoFactor(id string) {
	re.t.Helper()
	ctx := context.Background()
	secret := []byte("another secret")
	if err := re.users.BeginTOTP(ctx, id, secret); err != nil {
		re.t.Error(err)
	}
	if ok, err := re.users.EnableTOTP(ctx, id, secret, 1, nil); !ok || err != nil {
		re.t.Errorf("enable: %v %v", ok, err)
	}
}

// A change allowed without two-factor is refused for an account that has it.
func TestChangeRefusedWithAnotherTwoFactorState(t *testing.T) {
	t.Parallel()
	for _, ch := range changes() {
		switch ch.name {
		case "password change", "revoke token", "end other sessions", "end a session":
		default:
			continue
		}
		t.Run(ch.name+", API check", func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			call, _ := ch.prepare(re, c, u)
			before, _ := re.users.User(u.ID)
			re.store.afterByID.set(func() { re.turnOnTwoFactor(u.ID) })

			c.wantStatus(call(), http.StatusUnauthorized, "unauthenticated")

			if now, _ := re.users.User(u.ID); now.PasswordHash != before.PasswordHash {
				t.Error("the change was stored")
			}
			re.wantRefusal(ch.action)
		})
	}
	t.Run("password change, store check", func(t *testing.T) {
		t.Parallel()
		re, s := newWriteEnv(t)
		u := re.addUser("alice", "member")
		c := re.newClient()
		c.login("alice")
		s.next(func() { re.turnOnTwoFactor(u.ID) })

		c.wantStatus(c.post("/auth/password", changePasswordBody()), http.StatusUnauthorized, "unauthenticated")

		if now, _ := re.users.User(u.ID); now.PasswordHash != u.PasswordHash {
			t.Error("the change was stored")
		}
		re.wantRefusal("password.change")
	})
	t.Run("password change, confirmation", func(t *testing.T) {
		t.Parallel()
		re := newRaceEnv(t)
		u := re.addUser("alice", "member")
		c := re.newClient()
		c.login("alice")
		re.store.afterReplace.set(func() { re.turnOnTwoFactor(u.ID) })

		c.wantStatus(c.post("/auth/password", changePasswordBody()), http.StatusUnauthorized, "unauthenticated")

		if n := re.live(u.ID); n != 0 {
			t.Errorf("%d sessions left", n)
		}
		re.wantRefusal("password.change")
	})
	t.Run("reauthentication", func(t *testing.T) {
		t.Parallel()
		re := newRaceEnv(t)
		u := re.addUser("alice", "member")
		c := re.newClient()
		c.login("alice")
		re.ss.beforeCreate.set(func() { re.turnOnTwoFactor(u.ID) })

		r := c.post("/auth/reauth", map[string]string{"password": goodPassword})

		re.refused(c, r, u.ID, http.StatusUnauthorized, "unauthenticated")
		re.wantRefusal("session.reauth")
	})
}

func TestTokenIssueRefusedWithAnotherTwoFactorState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arm  func(re *raceEnv, change func())
	}{
		{"API check", func(re *raceEnv, change func()) { re.store.afterByID.set(change) }},
		{"store check", func(re *raceEnv, change func()) { re.ts.beforeInsert.set(change) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login("alice")
			tc.arm(re, func() { re.turnOnTwoFactor(u.ID) })

			r := c.post("/auth/tokens", map[string]any{"name": "ci"})

			c.wantStatus(r, http.StatusUnauthorized, "unauthenticated")
			if r.str("token") != "" {
				t.Error("a token was handed out")
			}
			recs, err := re.tokens.List(context.Background(), token.Filter{OwnerID: u.ID})
			if err != nil {
				t.Fatal(err)
			}
			for i := range recs {
				if recs[i].Active(re.now()) {
					t.Error("an active token is left")
				}
			}
			re.wantRefusal("token.issue")
		})
	}
}

func TestLinkRefusedWithAnotherTwoFactorState(t *testing.T) {
	t.Parallel()
	for _, inside := range []bool{false, true} {
		name := "API check"
		if inside {
			name = "store check"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			le, s := newWriteLinkEnv(t)
			change := func() { le.turnOnTwoFactor(le.id) }
			var atCallback func()
			if inside {
				s.next(change)
			} else {
				atCallback = change
			}

			r := le.link(atCallback)

			le.c.wantStatus(r, http.StatusSeeOther, "")
			if got := r.Header.Get("Location"); got != "/login?sso_error=failed" {
				t.Errorf("location = %q", got)
			}
			if n := le.linked(); n != 0 {
				t.Errorf("%d identities linked", n)
			}
			le.wantRefusal("identity.link")
		})
	}
}

func TestUnlinkRefusedWithAnotherTwoFactorState(t *testing.T) {
	t.Parallel()
	for _, inside := range []bool{false, true} {
		name := "API check"
		if inside {
			name = "store check"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			le, s := newWriteLinkEnv(t)
			le.c.wantStatus(le.link(nil), http.StatusSeeOther, "")
			ids := le.se.identityIDs(le.c)
			change := func() { le.turnOnTwoFactor(le.id) }
			if inside {
				s.next(change)
			} else {
				le.store.afterByID.set(change)
			}

			le.c.wantStatus(le.c.delete("/auth/identities/"+ids[0]), http.StatusUnauthorized, "unauthenticated")

			if n := le.linked(); n != 1 {
				t.Errorf("%d identities linked, want 1", n)
			}
			le.wantRefusal("identity.unlink")
		})
	}
}

// Enrollment compares the two-factor state in its own write and answers a
// conflict.
func TestEnrollmentKeepsItsConflict(t *testing.T) {
	t.Parallel()
	for _, ch := range changes() {
		if ch.name != "enroll" && ch.name != "confirm" {
			continue
		}
		for _, inside := range []bool{false, true} {
			name := ch.name + ", API check"
			if inside {
				name = ch.name + ", store check"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				re, s := newWriteEnv(t)
				u := re.addUser("alice", "member")
				c := re.newClient()
				call, _ := ch.prepare(re, c, u)
				change := func() {
					ctx := context.Background()
					now, _ := re.users.User(u.ID)
					if ok, err := re.users.EnableTOTP(ctx, u.ID, now.TOTPSecret, 1, nil); !ok || err != nil {
						t.Errorf("enable: %v %v", ok, err)
					}
				}
				if inside {
					s.next(change)
				} else {
					re.store.afterByID.set(change)
				}

				c.wantStatus(call(), http.StatusConflict, "conflict")
			})
		}
	}
}
