package webapi_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// writeStore records which account writes carry a [webapi.ChangeCheck], keeps
// the last one, and runs a hook inside the next write, before the store makes
// it.
type writeStore struct {
	*raceStore
	inWrite func()
	last    webapi.ChangeCheck
	// ignore drops the check of a link before the store sees it.
	ignore bool

	mu      sync.Mutex
	checked map[string]bool
}

func (s *writeStore) seen(ctx context.Context, name string) {
	check, ok := webapi.ChangeCheckFrom(ctx)
	s.mu.Lock()
	s.checked[name], s.last = ok, check
	hook := s.inWrite
	s.inWrite = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (s *writeStore) next(hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inWrite = hook
}

// writes returns, for each write made since the last call, whether it carried
// a check.
func (s *writeStore) writes() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.checked
	s.checked = map[string]bool{}
	return out
}

func (s *writeStore) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	s.seen(ctx, "ReplacePasswordHash")
	return s.raceStore.ReplacePasswordHash(ctx, id, old, fresh)
}

func (s *writeStore) BeginTOTP(ctx context.Context, id string, secret []byte) error {
	s.seen(ctx, "BeginTOTP")
	return s.raceStore.BeginTOTP(ctx, id, secret)
}

func (s *writeStore) EnableTOTP(ctx context.Context, id string, secret []byte, step int64, codes [][]byte) (bool, error) {
	s.seen(ctx, "EnableTOTP")
	return s.raceStore.EnableTOTP(ctx, id, secret, step, codes)
}

func (s *writeStore) DisableTOTP(ctx context.Context, id string) error {
	s.seen(ctx, "DisableTOTP")
	return s.raceStore.DisableTOTP(ctx, id)
}

func (s *writeStore) ReplaceRecoveryCodes(ctx context.Context, id string, codes [][]byte) error {
	s.seen(ctx, "ReplaceRecoveryCodes")
	return s.raceStore.ReplaceRecoveryCodes(ctx, id, codes)
}

func (s *writeStore) AdvanceTOTPStep(ctx context.Context, id string, prev, next int64) (bool, error) {
	s.seen(ctx, "AdvanceTOTPStep")
	return s.raceStore.AdvanceTOTPStep(ctx, id, prev, next)
}

func (s *writeStore) UseRecoveryCode(ctx context.Context, id, code string, digest []byte) (bool, error) {
	s.seen(ctx, "UseRecoveryCode")
	return s.raceStore.UseRecoveryCode(ctx, id, code, digest)
}

func (s *writeStore) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	s.seen(ctx, "CreateFederated")
	return s.raceStore.CreateFederated(ctx, c)
}

func (s *writeStore) LinkIdentity(ctx context.Context, id, iss, sub string) error {
	s.seen(ctx, "LinkIdentity")
	if s.ignore {
		ctx = webapi.ContextWithChangeCheck(ctx, nil)
	}
	return s.raceStore.LinkIdentity(ctx, id, iss, sub)
}

func (s *writeStore) UnlinkIdentity(ctx context.Context, id, iss, sub string) error {
	s.seen(ctx, "UnlinkIdentity")
	return s.raceStore.UnlinkIdentity(ctx, id, iss, sub)
}

// wrap puts the store around the race store of re, as the mutate step of
// newEnv.
func (s *writeStore) wrap(re *raceEnv, e *env) {
	re.wrap(e)
	s.raceStore, s.checked = re.store, map[string]bool{}
	e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return s }
}

func newWriteEnv(t *testing.T) (*raceEnv, *writeStore) {
	t.Helper()
	re, s := &raceEnv{}, &writeStore{}
	re.env = newEnv(t, func(e *env, _ *[]webapi.Option) { s.wrap(re, e) })
	return re, s
}

func newWriteLinkEnv(t *testing.T) (*linkEnv, *writeStore) {
	t.Helper()
	re, s := &raceEnv{}, &writeStore{}
	se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, func(e *env) { s.wrap(re, e) })
	re.env = se.env
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	return &linkEnv{raceEnv: re, se: se, c: c, id: u.ID}, s
}

// wantRefusal requires exactly one audited failure of action, for the reason
// account_changed.
func (re *raceEnv) wantRefusal(action string) {
	re.t.Helper()
	var reasons []string
	events := re.sink.Events()
	for i := range events {
		ev := &events[i]
		if ev.Action == action && ev.Outcome != "success" {
			reasons = append(reasons, ev.Reason)
		}
	}
	if len(reasons) != 1 || reasons[0] != "account_changed" {
		re.t.Errorf("failures of %s: %q, want one account_changed", action, reasons)
	}
}

// storeWrites are the changes of [changes] that go through the user store.
func storeWrites() []change {
	var out []change
	for _, ch := range changes() {
		switch ch.name {
		case "password change", "enroll", "confirm", "disable", "recovery codes":
			out = append(out, ch)
		}
	}
	return out
}

// A store returns what the check of a write refuses, and the API answers it.
func TestStoreRefusesAChange(t *testing.T) {
	t.Parallel()
	for _, ch := range storeWrites() {
		t.Run(ch.name, func(t *testing.T) {
			t.Parallel()
			re, s := newWriteEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			call, unchanged := ch.prepare(re, c, u)
			s.next(func() { re.endSessions(u.ID) })

			c.wantStatus(call(), http.StatusUnauthorized, "unauthenticated")

			if !unchanged() {
				t.Error("the change was stored")
			}
			re.wantRefusal(ch.action)
		})
		t.Run(ch.name+", check fails", func(t *testing.T) {
			t.Parallel()
			re, s := newWriteEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			call, unchanged := ch.prepare(re, c, u)
			s.next(func() {
				re.ss.mu.Lock()
				defer re.ss.mu.Unlock()
				re.ss.failLookup = errors.New("db down")
			})

			c.wantStatus(call(), http.StatusInternalServerError, "internal_error")

			if !unchanged() {
				t.Error("the change was stored")
			}
		})
	}
}

// The check of a write comes before the compare-and-swap of the hash, so a
// reset is answered as a refusal and not as a conflict.
func TestStoreRefusesAPasswordChangeAfterAReset(t *testing.T) {
	t.Parallel()
	re, s := newWriteEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	reset := re.newHash("an entirely different one")
	s.next(func() { re.reset(u.ID, reset) })

	c.wantStatus(c.post("/auth/password", changePasswordBody()), http.StatusUnauthorized, "unauthenticated")

	if now, _ := re.users.User(u.ID); now.PasswordHash != reset {
		t.Error("the change replaced the hash of the reset")
	}
	re.wantRefusal("password.change")
}

func TestStoreRefusesAnUnlink(t *testing.T) {
	t.Parallel()
	le, s := newWriteLinkEnv(t)
	le.c.wantStatus(le.link(nil), http.StatusSeeOther, "")
	ids := le.se.identityIDs(le.c)
	s.next(func() { le.endSessions(le.id) })

	le.c.wantStatus(le.c.delete("/auth/identities/"+ids[0]), http.StatusUnauthorized, "unauthenticated")

	if n := le.linked(); n != 1 {
		t.Errorf("%d identities linked, want 1", n)
	}
	le.wantRefusal("identity.unlink")
}

// A refused link stores nothing, so there is nothing to take back.
func TestStoreRefusesALink(t *testing.T) {
	t.Parallel()
	le, s := newWriteLinkEnv(t)
	s.next(func() { le.endSessions(le.id) })

	r := le.link(nil)

	le.c.wantStatus(r, http.StatusSeeOther, "")
	if got := r.Header.Get("Location"); got != "/login?sso_error=failed" {
		t.Errorf("location = %q", got)
	}
	if n := le.linked(); n != 0 {
		t.Errorf("%d identities linked", n)
	}
	if got := s.writes(); !maps.Equal(got, map[string]bool{"LinkIdentity": true}) {
		t.Errorf("writes (with a check) = %v, want the link only", got)
	}
	le.wantRefusal("identity.link")
}

// The writes no session asks for carry no check.
func TestWritesWithoutACheck(t *testing.T) {
	t.Parallel()
	t.Run("rehash at sign-in", func(t *testing.T) {
		t.Parallel()
		re, s := newWriteEnv(t)
		weak := testParams
		weak.Memory /= 2
		h, err := password.New(password.WithParams(weak))
		if err != nil {
			t.Fatal(err)
		}
		hash, err := h.Hash(t.Context(), goodPassword)
		if err != nil {
			t.Fatal(err)
		}
		re.users.Add(webapi.User{ID: "id-alice", Username: "alice", PasswordHash: hash})
		re.grants.set("id-alice", "member")
		re.newClient().login("alice")
		if got := s.writes(); !maps.Equal(got, map[string]bool{"ReplacePasswordHash": false}) {
			t.Errorf("writes (with a check) = %v", got)
		}
	})
	t.Run("second factor at sign-in", func(t *testing.T) {
		t.Parallel()
		re, s := newWriteEnv(t)
		re.addUser("alice", "member")
		c := re.newClient()
		c.login("alice")
		secret, codes := c.enableTOTP()
		want := map[string]bool{"BeginTOTP": true, "EnableTOTP": true}
		if got := s.writes(); !maps.Equal(got, want) {
			t.Errorf("writes of the enrollment = %v, want %v", got, want)
		}
		re.advance(otp.DefaultPeriod)
		for _, factor := range []map[string]string{{"code": re.totpCode(secret, 0)}, {"recovery_code": codes[0]}} {
			c := re.newClient()
			c.wantStatus(c.post("/auth/login", loginBody("alice", goodPassword)), http.StatusOK, "")
			c.wantStatus(c.post("/auth/login/2fa", factor), http.StatusOK, "")
		}
		want = map[string]bool{"AdvanceTOTPStep": false, "UseRecoveryCode": false}
		if got := s.writes(); !maps.Equal(got, want) {
			t.Errorf("writes of the sign-ins = %v, want %v", got, want)
		}
	})
	t.Run("first SSO sign-in", func(t *testing.T) {
		t.Parallel()
		le, s := newWriteLinkEnv(t)
		le.se.flow(le.newClient(), "/auth/sso/idp/start")
		if got := s.writes(); !maps.Equal(got, map[string]bool{"CreateFederated": false}) {
			t.Errorf("writes (with a check) = %v", got)
		}
	})
	t.Run("taking a link back", func(t *testing.T) {
		t.Parallel()
		le, s := newWriteLinkEnv(t)
		// A store that ignores the check: the API takes the link back.
		s.ignore = true
		le.store.afterLink.set(le.resetNow)
		le.link(nil)
		want := map[string]bool{"LinkIdentity": true, "UnlinkIdentity": false}
		if got := s.writes(); !maps.Equal(got, want) {
			t.Errorf("writes (with a check) = %v, want %v", got, want)
		}
		if n := le.linked(); n != 0 {
			t.Errorf("%d identities linked", n)
		}
	})
}

// The check compares the account the store gives it with the one the request
// relied on, and reads the session through the store's transaction.
func TestChangeCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// inTx says that the session store can read in a transaction.
		inTx bool
	}{{"sessions in the transaction", true}, {"sessions that cannot be", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &writeStore{}
			e := newEnv(t, func(e *env, _ *[]webapi.Option) {
				re := &raceEnv{}
				s.wrap(re, e)
				if tc.inTx {
					var err error
					if e.sessions, err = session.NewManager(session.NewMemoryStore(), session.WithClock(e.now)); err != nil {
						e.t.Fatal(err)
					}
				}
			})
			u := e.addUser("alice", "member")
			c := e.newClient()
			c.login("alice")
			c.enableTOTP()
			now, _ := e.users.User(u.ID)
			with := func(change func(*webapi.User)) webapi.User {
				out := now
				change(&out)
				return out
			}
			c.wantStatus(c.postEmpty("/auth/2fa/disable"), http.StatusNoContent, "")
			// The session is still live: ask its check about other accounts.
			check, ctx := s.last, t.Context()
			for name, got := range map[string]webapi.User{
				"missing or disabled": {},
				"two-factor reset":    with(func(u *webapi.User) { u.TOTPEnabled = false }),
				"enrolled again":      with(func(u *webapi.User) { u.TOTPSecret = []byte("another") }),
				"new password":        with(func(u *webapi.User) { u.PasswordHash = "another" }),
			} {
				if err := check(ctx, nil, got); !errors.Is(err, webapi.ErrAccountChanged) {
					t.Errorf("%s: %v, want ErrAccountChanged", name, err)
				}
			}
			if err := check(ctx, nil, now); err != nil {
				t.Errorf("unchanged account: %v", err)
			}
			// The memory store ignores the Querier.
			err := check(ctx, (*sql.DB)(nil), now)
			switch {
			case tc.inTx && err != nil:
				t.Errorf("in a transaction: %v", err)
			case !tc.inTx && (!errors.Is(err, session.ErrTxUnsupported) || errors.Is(err, webapi.ErrAccountChanged)):
				t.Errorf("in a transaction: %v, want ErrTxUnsupported", err)
			}
		})
	}
}
