package webapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// once is a hook that the next caller of fire runs, once.
type once struct {
	mu sync.Mutex
	f  func()
}

func (o *once) set(f func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.f = f
}

func (o *once) fire() {
	o.mu.Lock()
	f := o.f
	o.f = nil
	o.mu.Unlock()
	if f != nil {
		f()
	}
}

// raceStore is a user store whose accounts can be disabled, deleted and made
// to fail.
type raceStore struct {
	*webapitest.MemoryStore
	mu                sync.Mutex
	disabled, deleted map[string]bool
	failByID          error
	failByIdentity    error
	// afterByName and afterByID run after the next such lookup has read the
	// account; beforeLink and afterLink around the next identity link.
	afterByName, afterByID, beforeLink, afterLink once
	// omitSecret leaves TOTPSecret out of the username lookup.
	omitSecret bool
	// afterReplace runs after the next replacement of a password hash.
	afterReplace once
	links        int
	// errLink is returned by a link that took effect.
	errLink, errList, errUnlink error
}

func (s *raceStore) ReplacePasswordHash(ctx context.Context, userID, old, fresh string) (bool, error) {
	won, err := s.MemoryStore.ReplacePasswordHash(ctx, userID, old, fresh)
	s.afterReplace.fire()
	return won, err
}

func (s *raceStore) LinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	s.beforeLink.fire()
	s.mu.Lock()
	s.links++
	s.mu.Unlock()
	err := s.MemoryStore.LinkIdentity(ctx, userID, issuer, subject)
	s.afterLink.fire()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errLink != nil {
		return s.errLink
	}
	return err
}

func (s *raceStore) Identities(ctx context.Context, userID string) ([]webapi.Identity, error) {
	s.mu.Lock()
	fail := s.errList
	s.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return s.MemoryStore.Identities(ctx, userID)
}

func (s *raceStore) UnlinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	s.mu.Lock()
	fail := s.errUnlink
	s.mu.Unlock()
	if fail != nil {
		return fail
	}
	return s.MemoryStore.UnlinkIdentity(ctx, userID, issuer, subject)
}

func (s *raceStore) disable(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disabled[id] = true
}

func (s *raceStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disabled[id], s.deleted[id] = true, true
}

func (s *raceStore) fail(byID, byIdentity error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failByID, s.failByIdentity = byID, byIdentity
}

func (s *raceStore) UserByUsername(ctx context.Context, name string) (webapi.User, error) {
	u, err := s.MemoryStore.UserByUsername(ctx, name)
	s.mu.Lock()
	gone := s.deleted[u.ID]
	s.mu.Unlock()
	if gone {
		return webapi.User{}, webapi.ErrNotFound
	}
	if s.omitSecret {
		u.TOTPSecret = nil
	}
	s.afterByName.fire()
	return u, err
}

func (s *raceStore) UserByID(ctx context.Context, id string) (webapi.User, error) {
	s.mu.Lock()
	fail, gone := s.failByID, s.disabled[id]
	s.mu.Unlock()
	if fail != nil {
		return webapi.User{}, fail
	}
	if err := ctx.Err(); err != nil {
		return webapi.User{}, err
	}
	if gone {
		return webapi.User{}, webapi.ErrNotFound
	}
	u, err := s.MemoryStore.UserByID(ctx, id)
	s.afterByID.fire()
	return u, err
}

func (s *raceStore) UserByIdentity(ctx context.Context, issuer, subject string) (webapi.User, error) {
	s.mu.Lock()
	fail := s.failByIdentity
	s.mu.Unlock()
	if fail != nil {
		return webapi.User{}, fail
	}
	return s.MemoryStore.UserByIdentity(ctx, issuer, subject)
}

// raceSessions runs a hook before and after a session is stored, after
// whatever allowed it, and before and after a rotation revokes the old session,
// which auth/session does once the new one is stored.
type raceSessions struct {
	session.Store
	beforeCreate, beforeRotateRevoke once
	afterCreate, afterRotateRevoke   once
	mu                               sync.Mutex
	// errRevokeUser fails the next ending of a user's sessions, errCreate the
	// next session that is stored.
	errRevokeUser, errCreate error
	failRevoke               error
	failList                 error
	failLookup               error
}

func (s *raceSessions) ByDigest(ctx context.Context, digest []byte) (session.Session, []byte, error) {
	s.mu.Lock()
	fail := s.failLookup
	s.mu.Unlock()
	if fail != nil {
		return session.Session{}, nil, fail
	}
	return s.Store.ByDigest(ctx, digest)
}

func (s *raceSessions) List(ctx context.Context, userID string) ([]session.Session, error) {
	s.mu.Lock()
	fail := s.failList
	s.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return s.Store.List(ctx, userID)
}

func (s *raceSessions) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	s.mu.Lock()
	fail := s.errRevokeUser
	s.errRevokeUser = nil
	s.mu.Unlock()
	if fail != nil {
		return 0, fail
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.Store.RevokeUser(ctx, userID, exceptID, reason, at)
}

func (s *raceSessions) Create(ctx context.Context, v session.Session, digest, csrf []byte) error {
	s.beforeCreate.fire()
	s.mu.Lock()
	fail := s.errCreate
	s.errCreate = nil
	s.mu.Unlock()
	if fail != nil {
		return fail
	}
	err := s.Store.Create(ctx, v, digest, csrf)
	s.afterCreate.fire()
	return err
}

func (s *raceSessions) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	if reason == session.ReasonRotated {
		s.beforeRotateRevoke.fire()
	}
	s.mu.Lock()
	fail := s.failRevoke
	s.mu.Unlock()
	if fail != nil {
		return fail
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.Store.Revoke(ctx, digest, reason, at)
	if reason == session.ReasonRotated {
		s.afterRotateRevoke.fire()
	}
	return err
}

// raceTokens runs a hook before a token is stored.
type raceTokens struct {
	token.Store[webapi.TokenScope]
	beforeInsert once
	afterInsert  once
	failRevoke   error
}

func (s *raceTokens) Insert(ctx context.Context, r token.Record[webapi.TokenScope], digest []byte) error {
	s.beforeInsert.fire()
	err := s.Store.Insert(ctx, r, digest)
	s.afterInsert.fire()
	return err
}

func (s *raceTokens) Revoke(ctx context.Context, id string, at time.Time) error {
	if s.failRevoke != nil {
		return s.failRevoke
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.Revoke(ctx, id, at)
}

type raceEnv struct {
	*env
	store *raceStore
	ss    *raceSessions
	ts    *raceTokens
}

// wrap puts the race stores into e; it runs as the mutate step of newEnv.
func (re *raceEnv) wrap(e *env) {
	e.t.Helper()
	re.store = &raceStore{MemoryStore: e.users, disabled: map[string]bool{}, deleted: map[string]bool{}}
	e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return re.store }
	re.ss = &raceSessions{Store: session.NewMemoryStore()}
	re.ts = &raceTokens{Store: token.NewMemoryStore[webapi.TokenScope]()}
	var err error
	if e.sessions, err = session.NewManager(re.ss, session.WithClock(e.now)); err != nil {
		e.t.Fatal(err)
	}
	if e.tokens, err = token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), re.ts, token.WithClock(e.now)); err != nil {
		e.t.Fatal(err)
	}
}

func newRaceEnv(t *testing.T) *raceEnv {
	t.Helper()
	re := &raceEnv{}
	re.env = newEnv(t, func(e *env, _ *[]webapi.Option) { re.wrap(e) })
	return re
}

func newSSORaceEnv(t *testing.T, extra ...webapi.Option) (*raceEnv, *ssoEnv) {
	t.Helper()
	re := &raceEnv{}
	se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, re.wrap, extra...)
	re.env = se.env
	return re, se
}

// reset is a service's password reset: the account first, its sessions second.
func (re *raceEnv) reset(id, hash string) {
	re.t.Helper()
	ctx := context.Background()
	u, _ := re.users.User(id)
	if ok, err := re.users.ReplacePasswordHash(ctx, id, u.PasswordHash, hash); !ok || err != nil {
		re.t.Errorf("reset: %v %v", ok, err)
	}
	re.endSessions(id)
}

func (re *raceEnv) endSessions(id string) {
	re.t.Helper()
	if _, err := re.sessions.RevokeUser(context.Background(), id, "", "admin"); err != nil {
		re.t.Errorf("revoke: %v", err)
	}
}

func (re *raceEnv) newHash(pw string) string {
	re.t.Helper()
	h, err := re.hasher.Hash(context.Background(), pw)
	if err != nil {
		re.t.Fatal(err)
	}
	return h
}

// live is how many sessions of the user are not revoked.
func (re *raceEnv) live(id string) int {
	re.t.Helper()
	list, err := re.sessions.List(context.Background(), id)
	if err != nil {
		re.t.Fatal(err)
	}
	return len(list)
}

// refused requires that r answered with status and code, that it set no
// session cookie and that the user has no session left.
func (re *raceEnv) refused(c *client, r resp, id string, status int, code string) {
	re.t.Helper()
	c.wantStatus(r, status, code)
	for _, v := range r.Header.Values("Set-Cookie") {
		if strings.HasPrefix(v, "session=") {
			re.t.Errorf("a session cookie was set: %q", v)
		}
	}
	if n := re.live(id); n != 0 {
		re.t.Errorf("%d sessions left", n)
	}
}

func loginBody(name, pw string) map[string]string {
	return map[string]string{"username": name, "password": pw}
}

func TestLoginRefusedWhenAccountChangesBeforeTheSession(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(re *raceEnv, id string)
	}{
		{"password reset", func(re *raceEnv, id string) { re.reset(id, re.newHash("an entirely different one")) }},
		{"password removed", func(re *raceEnv, id string) { re.reset(id, "") }},
		{"account locked", func(re *raceEnv, id string) { re.reset(id, "!locked") }},
		{"disabled", func(re *raceEnv, id string) { re.store.disable(id); re.endSessions(id) }},
		{"deleted", func(re *raceEnv, id string) { re.store.remove(id); re.endSessions(id) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			re.ss.beforeCreate.set(func() { tc.change(re, u.ID) })
			r := c.post("/auth/login", loginBody("alice", goodPassword))
			re.refused(c, r, u.ID, http.StatusUnauthorized, "invalid_credentials")
			if c.cookieValue("session") != "" {
				t.Error("the client holds a session cookie")
			}
			if !slices.Contains(re.actions(), "login:failure") || slices.Contains(re.actions(), "login:success") {
				t.Errorf("audit: %v", re.actions())
			}
		})
	}
}

func TestLoginFailsClosedWhenTheAccountCannotBeReadAgain(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	re.ss.beforeCreate.set(func() { re.store.fail(errors.New("db down"), nil) })
	r := c.post("/auth/login", loginBody("alice", goodPassword))
	re.refused(c, r, u.ID, http.StatusInternalServerError, "internal_error")
}

// A revocation that fails is logged; the token was never handed out.
func TestLoginRefusedWhenTheRevocationFails(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	re.ss.beforeCreate.set(func() {
		re.store.disable(u.ID)
		re.ss.mu.Lock()
		defer re.ss.mu.Unlock()
		re.ss.failRevoke = errors.New("db down")
	})
	r := c.post("/auth/login", loginBody("alice", goodPassword))
	c.wantStatus(r, http.StatusUnauthorized, "invalid_credentials")
	if c.cookieValue("session") != "" {
		t.Error("the client holds a session cookie")
	}
}

func TestLoginRefusedWhenTwoFactorIsTurnedOnBeforeTheSession(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	re.ss.beforeCreate.set(func() {
		ctx := context.Background()
		secret := []byte("12345678901234567890")
		if err := re.users.BeginTOTP(ctx, u.ID, secret); err != nil {
			t.Error(err)
		}
		if ok, err := re.users.EnableTOTP(ctx, u.ID, secret, 0, nil); !ok || err != nil {
			t.Error(ok, err)
		}
	})
	r := c.post("/auth/login", loginBody("alice", goodPassword))
	re.refused(c, r, u.ID, http.StatusUnauthorized, "invalid_credentials")
}

// Two sign-ins at once both work when both find the stored hash out of date:
// the second one reads it, the first one runs whole, then the second one
// verifies the old hash and loses the rehash.
func TestConcurrentSignInsBothWorkAcrossARehash(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reset bool
	}{{"same password", false}, {"reset in between", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			weak := testParams
			weak.Memory /= 2
			h, err := password.New(password.WithParams(weak))
			if err != nil {
				t.Fatal(err)
			}
			old, err := h.Hash(context.Background(), goodPassword)
			if err != nil {
				t.Fatal(err)
			}
			re.reset(u.ID, old)

			first, second := re.newClient(), re.newClient()
			re.store.afterByName.set(func() {
				first.login("alice")
				if now, _ := re.users.User(u.ID); now.PasswordHash == old {
					t.Error("the first sign-in did not rehash")
				}
				if tc.reset {
					re.reset(u.ID, re.newHash("an entirely different one"))
				}
			})
			r := second.post("/auth/login", loginBody("alice", goodPassword))
			if tc.reset {
				re.refused(second, r, u.ID, http.StatusUnauthorized, "invalid_credentials")
				return
			}
			second.wantStatus(r, http.StatusOK, "")
			for _, c := range []*client{first, second} {
				if c.get("/auth/me").json()["authenticated"] != true {
					t.Error("a sign-in did not work")
				}
			}
			if n := re.live(u.ID); n != 2 {
				t.Errorf("%d sessions, want 2", n)
			}
		})
	}
}

// Changes of a session: the account changes between the revocation of the old
// session and the storing of the new one, where ending the user's sessions
// cannot see the new one.
func TestSessionChangeRefusedWhenAccountChanges(t *testing.T) {
	t.Parallel()
	reset := func(re *raceEnv, id string) { re.reset(id, re.newHash("an entirely different one")) }
	disable := func(re *raceEnv, id string) { re.store.disable(id); re.endSessions(id) }
	drop2FA := func(re *raceEnv, id string) {
		if err := re.users.DisableTOTP(context.Background(), id); err != nil {
			re.t.Error(err)
		}
		re.endSessions(id)
	}
	type call func(re *raceEnv, c *client, secret []byte) resp
	secondFactor := func(re *raceEnv, c *client, secret []byte) resp {
		return c.post("/auth/login/2fa", map[string]string{"code": re.totpCode(secret, 1)})
	}
	reauthPassword := func(_ *raceEnv, c *client, _ []byte) resp {
		return c.post("/auth/reauth", map[string]string{"password": goodPassword})
	}
	reauthCode := func(re *raceEnv, c *client, secret []byte) resp {
		return c.post("/auth/reauth", map[string]string{"code": re.totpCode(secret, 1)})
	}
	changePassword := func(_ *raceEnv, c *client, _ []byte) resp {
		return c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": "a brand new passphrase"})
	}
	enrollAgain := func(re *raceEnv, id string) {
		ctx := context.Background()
		if err := re.users.DisableTOTP(ctx, id); err != nil {
			re.t.Error(err)
		}
		secret := []byte("another secret entirely")
		if err := re.users.BeginTOTP(ctx, id, secret); err != nil {
			re.t.Error(err)
		}
		if ok, err := re.users.EnableTOTP(ctx, id, secret, 0, nil); !ok || err != nil {
			re.t.Error(ok, err)
		}
		re.endSessions(id)
	}
	cases := []struct {
		name string
		// totp turns two-factor on first; limited then signs in again, up to
		// the second factor.
		totp, limited bool
		call          call
		change        func(*raceEnv, string)
		action        string
	}{
		{"second factor, password reset", true, true, secondFactor, reset, "mfa.verify"},
		{"second factor, disabled", true, true, secondFactor, disable, "mfa.verify"},
		{"second factor, two-factor reset", true, true, secondFactor, drop2FA, "mfa.verify"},
		{"second factor, two-factor enrolled again", true, true, secondFactor, enrollAgain, "mfa.verify"},
		{"reauth by password, password reset", false, false, reauthPassword, reset, "session.reauth"},
		{"reauth by code, password reset", true, false, reauthCode, reset, "session.reauth"},
		{"password change, password reset", false, false, changePassword, reset, "password.change"},
		{"password change, disabled", false, false, changePassword, disable, "password.change"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login("alice")
			var secret []byte
			if tc.totp {
				secret, _ = c.enableTOTP()
			}
			if tc.limited {
				c.wantStatus(c.post("/auth/login", loginBody("alice", goodPassword)), http.StatusOK, "")
			}
			re.ss.beforeCreate.set(func() { tc.change(re, u.ID) })
			r := tc.call(re, c, secret)
			re.refused(c, r, u.ID, http.StatusUnauthorized, "unauthenticated")
			if !slices.Contains(re.actions(), tc.action+":failure") {
				t.Errorf("audit: %v", re.actions())
			}
		})
	}
}

// The first sign-in after a rehash by someone else keeps a session change
// working when the request verified the password itself.
func TestReauthWorksAcrossAConcurrentRehash(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	re.ss.beforeCreate.set(func() {
		now, _ := re.users.User(u.ID)
		if ok, err := re.users.ReplacePasswordHash(context.Background(), u.ID, now.PasswordHash, re.newHash(goodPassword)); !ok || err != nil {
			t.Error(ok, err)
		}
	})
	c.wantStatus(c.post("/auth/reauth", map[string]string{"password": goodPassword}), http.StatusOK, "")
	if re.live(u.ID) != 1 {
		t.Errorf("%d sessions, want 1", re.live(u.ID))
	}
}

func TestConfirmTOTPRefusedWhenTwoFactorIsReset(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	enrolled := c.postEmpty("/auth/2fa/enroll")
	secret, err := otp.DecodeSecret(enrolled.str("secret"))
	if err != nil {
		t.Fatal(err)
	}
	re.ss.beforeCreate.set(func() {
		if err := re.users.DisableTOTP(context.Background(), u.ID); err != nil {
			t.Error(err)
		}
		re.endSessions(u.ID)
	})
	r := c.post("/auth/2fa/confirm", map[string]string{"code": re.totpCode(secret, 0)})
	re.refused(c, r, u.ID, http.StatusUnauthorized, "unauthenticated")
	if len(r.list("recovery_codes")) != 0 {
		t.Error("recovery codes were shown")
	}
	// Two-factor was turned on all the same, and the audit trail says so.
	got := re.actions()
	if !slices.Contains(got, "mfa.enable:success") || !slices.Contains(got, "mfa.enable_session:failure") ||
		slices.Contains(got, "mfa.enable:failure") {
		t.Errorf("audit: %v", got)
	}
}

func TestSessionChangeFailsClosedWhenTheAccountCannotBeReadAgain(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	re.ss.beforeCreate.set(func() { re.store.fail(errors.New("db down"), nil) })
	r := c.post("/auth/reauth", map[string]string{"password": goodPassword})
	re.refused(c, r, u.ID, http.StatusInternalServerError, "internal_error")
}

func TestTokenIssueRefusedWhenAccountChanges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(re *raceEnv, id string)
		status int
		code   string
	}{
		{"password reset", func(re *raceEnv, id string) { re.reset(id, re.newHash("an entirely different one")) }, http.StatusUnauthorized, "unauthenticated"},
		{"sessions ended only", (*raceEnv).endSessions, http.StatusUnauthorized, "unauthenticated"},
		{"disabled", func(re *raceEnv, id string) { re.store.disable(id) }, http.StatusUnauthorized, "unauthenticated"},
		{"read fails", func(re *raceEnv, _ string) { re.store.fail(errors.New("db down"), nil) }, http.StatusInternalServerError, "internal_error"},
		{"revocation fails", func(re *raceEnv, id string) {
			re.store.disable(id)
			re.ts.failRevoke = errors.New("db down")
		}, http.StatusUnauthorized, "unauthenticated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re := newRaceEnv(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login("alice")
			re.ts.beforeInsert.set(func() { tc.change(re, u.ID) })
			r := c.post("/auth/tokens", map[string]any{"name": "ci"})
			c.wantStatus(r, tc.status, tc.code)
			if r.str("token") != "" {
				t.Error("a token was handed out")
			}
			if re.ts.failRevoke != nil {
				return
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
		})
	}
}

func TestSSOSignInRefusedWhenAccountChanges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(re *raceEnv, id, issuer string)
		status int // 303 is the redirect of a failed sign-in
	}{
		{"disabled", func(re *raceEnv, id, _ string) { re.store.disable(id) }, http.StatusSeeOther},
		{"identity unlinked", func(re *raceEnv, id, issuer string) {
			// The account keeps a password, so the last identity may go.
			u, _ := re.users.User(id)
			if _, err := re.users.ReplacePasswordHash(context.Background(), id, u.PasswordHash, re.newHash(goodPassword)); err != nil {
				re.t.Error(err)
			}
			if err := re.users.UnlinkIdentity(context.Background(), id, issuer, "user-1"); err != nil {
				re.t.Error(err)
			}
		}, http.StatusSeeOther},
		{"account read fails", func(re *raceEnv, _, _ string) { re.store.fail(errors.New("db down"), nil) }, http.StatusInternalServerError},
		{"identity read fails", func(re *raceEnv, _, _ string) { re.store.fail(nil, errors.New("db down")) }, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			re, se := newSSORaceEnv(t)
			first := re.newClient()
			se.flow(first, "/auth/sso/idp/start")
			id := signedInID(first)
			re.endSessions(id)

			c := re.newClient()
			re.ss.beforeCreate.set(func() { tc.change(re, id, se.idp.Issuer()) })
			r := se.flow(c, "/auth/sso/idp/start")
			re.refused(c, r, id, tc.status, "")
			if tc.status == http.StatusSeeOther && r.Header.Get("Location") != "/login?sso_error=failed" {
				t.Errorf("location = %q", r.Header.Get("Location"))
			}
		})
	}
}

// An SSO sign-in does not rest on the password: a change of it is no reason
// to refuse.
func TestSSOSignInIgnoresAPasswordChange(t *testing.T) {
	t.Parallel()
	re, se := newSSORaceEnv(t)
	first := re.newClient()
	se.flow(first, "/auth/sso/idp/start")
	id := signedInID(first)
	c := re.newClient()
	re.ss.beforeCreate.set(func() { re.reset(id, re.newHash(goodPassword)) })
	se.flow(c, "/auth/sso/idp/start")
	if c.get("/auth/me").json()["authenticated"] != true {
		t.Error("the SSO sign-in was refused")
	}
}

func TestSSOReauthRefusedWhenAccountChanges(t *testing.T) {
	t.Parallel()
	re, se := newSSORaceEnv(t)
	c := re.newClient()
	se.flow(c, "/auth/sso/idp/start")
	id := signedInID(c)
	re.ss.beforeCreate.set(func() { re.reset(id, re.newHash(goodPassword)) })
	r := se.flow(c, "/auth/sso/idp/start?reauth=1")
	re.refused(c, r, id, http.StatusSeeOther, "")
	if got := r.Header.Get("Location"); got != "/login?sso_error=failed" {
		t.Errorf("location = %q", got)
	}
}

// signedInID is the ID of the user c is signed in as.
func signedInID(c *client) string {
	c.t.Helper()
	id, ok := userID(c.get("/auth/me").json()).(string)
	if !ok {
		c.t.Fatal("not signed in")
	}
	return id
}

// A password sign-in does not need the two-factor secret from the username
// lookup: the session is limited until the current second factor.
func TestSignInWithoutTheSecretInTheUsernameLookup(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	secret, _ := c.enableTOTP()
	re.store.omitSecret = true

	c = re.newClient()
	r := c.login("alice")
	if r.json()["mfa_required"] != true {
		t.Errorf("body: %s", r.Raw)
	}
	c.wantStatus(c.post("/auth/login/2fa", map[string]string{"code": re.totpCode(secret, 1)}), http.StatusOK, "")
}

func TestRefusedSignInKeepsTheBrowsersSession(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	alice, bob := re.addUser("alice", "member"), re.addUser("bob", "member")
	c := re.newClient()
	c.login("alice")
	re.store.disable(bob.ID)
	c.wantStatus(c.post("/auth/login", loginBody("bob", goodPassword)), http.StatusUnauthorized, "invalid_credentials")
	if got := userID(c.get("/auth/me").json()); got != alice.ID {
		t.Errorf("signed in as %v, want %s", got, alice.ID)
	}
	if n := re.live(bob.ID); n != 0 {
		t.Errorf("%d sessions of the refused account", n)
	}
}

// post runs a POST straight through the handler with a context that the test
// cancels, as a client that leaves does.
func (re *raceEnv) post(ctx context.Context, path, body string, header http.Header) int {
	re.t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, re.srv.URL+path, strings.NewReader(body))
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", re.srv.URL)
	w := httptest.NewRecorder()
	re.srv.Config.Handler.ServeHTTP(w, req)
	return w.Code
}

func TestRefusedSessionIsRevokedAfterTheClientLeft(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	re.ss.afterCreate.set(cancel)
	body := `{"username":"alice","password":"` + goodPassword + `"}`
	if code := re.post(ctx, "/auth/login", body, http.Header{}); code == http.StatusOK {
		t.Errorf("status %d", code)
	}
	if n := re.live(u.ID); n != 0 {
		t.Errorf("%d sessions left", n)
	}
}

func TestRefusedTokenIsRevokedAfterTheClientLeft(t *testing.T) {
	t.Parallel()
	re := newRaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stored := false
	re.ts.afterInsert.set(func() { stored = true; cancel() })
	header := http.Header{}
	header.Set("Cookie", "session="+c.cookieValue("session"))
	header.Set("X-CSRF-Token", c.csrf)
	if code := re.post(ctx, "/auth/tokens", `{"name":"ci"}`, header); code == http.StatusCreated {
		t.Errorf("status %d", code)
	}
	recs, err := re.tokens.List(context.Background(), token.Filter{OwnerID: u.ID})
	if err != nil {
		t.Fatal(err)
	}
	// List leaves revoked tokens out.
	if !stored || len(recs) != 0 {
		t.Errorf("stored=%v, live tokens: %+v", stored, recs)
	}
}

func TestSSOSignInRefusedWhenTwoFactorIsTurnedOn(t *testing.T) {
	t.Parallel()
	re, se := newSSORaceEnv(t, webapi.WithSSOSecondFactor(true))
	first := re.newClient()
	se.flow(first, "/auth/sso/idp/start")
	id := signedInID(first)
	re.endSessions(id)
	re.ss.beforeCreate.set(func() {
		ctx := context.Background()
		secret := []byte("12345678901234567890")
		if err := re.users.BeginTOTP(ctx, id, secret); err != nil {
			t.Error(err)
		}
		if ok, err := re.users.EnableTOTP(ctx, id, secret, 0, nil); !ok || err != nil {
			t.Error(ok, err)
		}
	})
	c := re.newClient()
	r := se.flow(c, "/auth/sso/idp/start")
	re.refused(c, r, id, http.StatusSeeOther, "")
}

func TestSSOReauthRefusedWhenTheIdentityIsUnlinked(t *testing.T) {
	t.Parallel()
	re, se := newSSORaceEnv(t)
	c := re.newClient()
	se.flow(c, "/auth/sso/idp/start")
	id := signedInID(c)
	// A password, so that the only identity may be unlinked.
	if ok, err := re.users.ReplacePasswordHash(context.Background(), id, "", re.newHash(goodPassword)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	re.ss.beforeCreate.set(func() {
		if err := re.users.UnlinkIdentity(context.Background(), id, se.idp.Issuer(), "user-1"); err != nil {
			t.Error(err)
		}
	})
	r := se.flow(c, "/auth/sso/idp/start?reauth=1")
	re.refused(c, r, id, http.StatusSeeOther, "")
}

// linkEnv is a signed-in password user about to link an identity.
type linkEnv struct {
	*raceEnv
	se *ssoEnv
	c  *client
	id string
}

func newLinkEnv(t *testing.T) *linkEnv {
	t.Helper()
	re, se := newSSORaceEnv(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login("alice")
	return &linkEnv{raceEnv: re, se: se, c: c, id: u.ID}
}

// link runs the link flow; atCallback runs once the callback request has been
// authenticated.
func (le *linkEnv) link(atCallback func()) resp {
	le.t.Helper()
	r := le.c.postEmpty("/auth/sso/idp/link")
	le.c.wantStatus(r, http.StatusOK, "")
	cb := le.se.idp.Authorize(le.t.Context(), r.str("url"))
	le.store.afterByID.set(atCallback)
	return le.c.get(cb.RequestURI())
}

func (le *linkEnv) linked() int {
	le.t.Helper()
	list, err := le.users.Identities(context.Background(), le.id)
	if err != nil {
		le.t.Fatal(err)
	}
	return len(list)
}

func (le *linkEnv) resetNow() { le.reset(le.id, le.newHash("an entirely different one")) }

func TestLinkRefusedWhenTheAccountChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// arm sets the change up; atCallback is the hook of the callback.
		arm   func(le *linkEnv) (atCallback func())
		links int
	}{
		{"reset before the link", func(le *linkEnv) func() { return le.resetNow }, 0},
		{"reset as the link is written", func(le *linkEnv) func() { le.store.beforeLink.set(le.resetNow); return nil }, 1},
		{"reset after the link", func(le *linkEnv) func() { le.store.afterLink.set(le.resetNow); return nil }, 1},
		{"sessions ended after the link", func(le *linkEnv) func() {
			le.store.afterLink.set(func() { le.endSessions(le.id) })
			return nil
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			le := newLinkEnv(t)
			r := le.link(tc.arm(le))
			le.c.wantStatus(r, http.StatusSeeOther, "")
			if got := r.Header.Get("Location"); got != "/login?sso_error=failed" {
				t.Errorf("location = %q", got)
			}
			if n := le.linked(); n != 0 {
				t.Errorf("%d identities linked", n)
			}
			if le.store.links != tc.links {
				t.Errorf("%d links written, want %d", le.store.links, tc.links)
			}
			if got := le.actions(); !slices.Contains(got, "identity.link:failure") || slices.Contains(got, "identity.link:success") {
				t.Errorf("audit: %v", got)
			}
		})
	}
}

// A sign-in through the new link, before it is taken back, does not survive.
func TestRefusedLinkEndsTheSessionsItOpened(t *testing.T) {
	t.Parallel()
	le := newLinkEnv(t)
	intruder := le.newClient()
	le.store.afterLink.set(func() {
		le.resetNow()
		le.se.flow(intruder, "/auth/sso/idp/start")
		if signedInID(intruder) != le.id {
			t.Error("the new link did not sign in")
		}
	})
	le.link(nil)
	if n := le.live(le.id); n != 0 {
		t.Errorf("%d sessions left", n)
	}
}

func TestRefusedLinkKeepsAnIdentityLinkedBefore(t *testing.T) {
	t.Parallel()
	le := newLinkEnv(t)
	le.c.wantStatus(le.link(nil), http.StatusSeeOther, "")
	le.store.afterLink.set(le.resetNow)
	r := le.link(nil)
	if got := r.Header.Get("Location"); got != "/login?sso_error=failed" {
		t.Errorf("location = %q", got)
	}
	if n := le.linked(); n != 1 {
		t.Errorf("%d identities linked, want 1", n)
	}
}

func TestLinkFailsClosed(t *testing.T) {
	t.Parallel()
	down := errors.New("db down")
	for _, tc := range []struct {
		name       string
		arm        func(le *linkEnv) (atCallback func())
		linked     int
		sessionEnd bool
	}{
		{"account read fails before the link", func(le *linkEnv) func() {
			return func() { le.store.fail(down, nil) }
		}, 0, false},
		{"account read fails after the link", func(le *linkEnv) func() {
			le.store.afterLink.set(func() { le.store.fail(down, nil) })
			return nil
		}, 0, false},
		{"identity list fails", func(le *linkEnv) func() { return func() { le.store.errList = down } }, 0, false},
		{"link fails after it took effect", func(le *linkEnv) func() { le.store.errLink = down; return nil }, 0, false},
		{"unlink fails", func(le *linkEnv) func() {
			le.store.errUnlink = down
			le.store.afterLink.set(le.resetNow)
			return nil
		}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			le := newLinkEnv(t)
			r := le.link(tc.arm(le))
			if tc.sessionEnd {
				le.c.wantStatus(r, http.StatusSeeOther, "")
			} else {
				le.c.wantStatus(r, http.StatusInternalServerError, "internal_error")
			}
			if n := le.linked(); n != tc.linked {
				t.Errorf("%d identities linked, want %d", n, tc.linked)
			}
		})
	}
}

func TestRefusedLinkWhenItsSessionsCannotBeEnded(t *testing.T) {
	t.Parallel()
	le := newLinkEnv(t)
	le.store.afterLink.set(func() {
		le.resetNow()
		le.ss.mu.Lock()
		defer le.ss.mu.Unlock()
		le.ss.failList = errors.New("db down")
	})
	le.c.wantStatus(le.link(nil), http.StatusSeeOther, "")
	if n := le.linked(); n != 0 {
		t.Errorf("%d identities linked", n)
	}
}
