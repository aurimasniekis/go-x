package sqlusers_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

func TestDisableEndsAccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice", "member")
	alive := e.signIn(a.ID)
	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	if s, tok := alive(); s || tok {
		t.Errorf("after disable: session %v, token %v", s, tok)
	}
	for name, err := range map[string]error{
		"by id":       second(e.store.UserByID(ctx, a.ID)),
		"by username": second(e.store.UserByUsername(ctx, "alice")),
	} {
		if !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(e.engine.RolesIn(a.ID, domain)) != 0 {
		t.Error("a disabled account keeps roles")
	}
	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(false)}))
	if s, tok := alive(); s || tok {
		t.Errorf("after enable: session %v, token %v", s, tok)
	}
	if !slices.Equal(e.revoked, []string{a.ID + " account_disabled", a.ID + " account_enabled"}) {
		t.Errorf("WithRevoke calls = %v", e.revoked)
	}
}

// A request that passed its checks before a disable can store its session or
// token after the revocation. Enabling revokes again.
func TestEnableEndsAccessCreatedWhileDisabled(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]sqlusers.Change{
		"enable":                 {Disabled: new(false)},
		"enable with a password": {Disabled: new(false), Password: new("another")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			ctx := t.Context()
			a := e.user("alice", "member")
			must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
			alive := e.signIn(a.ID)
			must(t, e.update(ctx, a.ID, change))
			if s, tok := alive(); s || tok {
				t.Errorf("after enable: session %v, token %v", s, tok)
			}
		})
	}
}

func TestEnableRollsBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice")
	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	e.failTokens.Store(true)
	if err := e.update(ctx, a.ID, sqlusers.Change{Disabled: new(false)}); !errors.Is(err, errBoom) {
		t.Fatalf("error = %v", err)
	}
	if !e.get(a.ID).Disabled {
		t.Error("the account was enabled")
	}
}

type countingHasher struct{ n atomic.Int64 }

func (h *countingHasher) Hash(context.Context, string) (string, error) {
	h.n.Add(1)
	return "hash", nil
}

func TestRefusedBeforeHashing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	e.user("root", "admin")
	a := e.user("alice", "member")
	h := &countingHasher{}
	svc, err := sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions),
		sqlusers.WithRBAC(e.engine), sqlusers.WithHasher(h), sqlusers.WithCaller(callerFrom))
	must(t, err)
	_, err = svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "eve", Password: "secret"})
	wantErr(t, err, sqlusers.ErrUsersExist, apperr.CodeConflict)
	_, err = svc.Create(as(ctx, a.ID), sqlusers.NewAccount{Username: "eve", Password: "secret"})
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	_, err = svc.Update(as(ctx, a.ID), a.ID, sqlusers.Change{Password: new("secret")}, a.Version)
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	if n := h.n.Load(); n != 0 {
		t.Errorf("hashed %d times", n)
	}
}

func TestDisabledAccountTakesNoSignInWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice")
	before := e.get(a.ID)
	must(t, e.store.BeginTOTP(ctx, a.ID, []byte("s")))
	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	if ok, err := e.store.ReplacePasswordHash(ctx, a.ID, "hashed:pw-alice", "other"); ok || err != nil {
		t.Errorf("ReplacePasswordHash = %v, %v", ok, err)
	}
	if ok, err := e.store.EnableTOTP(ctx, a.ID, []byte("s"), 1, [][]byte{{1}}); ok || err != nil {
		t.Errorf("EnableTOTP = %v, %v", ok, err)
	}
	for name, err := range map[string]error{
		"BeginTOTP":            e.store.BeginTOTP(ctx, a.ID, []byte("t")),
		"DisableTOTP":          e.store.DisableTOTP(ctx, a.ID),
		"ReplaceRecoveryCodes": e.store.ReplaceRecoveryCodes(ctx, a.ID, [][]byte{{2}}),
	} {
		if !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := e.get(a.ID); got.TwoFactor || got.HasPassword != before.HasPassword {
		t.Errorf("account changed: %+v", got)
	}
}

func TestDeleteEndsAccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.user("alice")
	alive := e.signIn(a.ID)
	must(t, e.deleteUser(t.Context(), a.ID))
	if s, tok := alive(); s || tok {
		t.Errorf("after delete: session %v, token %v", s, tok)
	}
	if !slices.Equal(e.revoked, []string{a.ID + " account_deleted"}) {
		t.Errorf("WithRevoke calls = %v", e.revoked)
	}
}

func TestPasswordAndTwoFactorEndSessionsOnly(t *testing.T) {
	t.Parallel()
	cases := map[string]func(e *env, id string) error{
		"password": func(e *env, id string) error {
			return e.update(e.tb.Context(), id, sqlusers.Change{Password: new("another")})
		},
		"two-factor reset": func(e *env, id string) error {
			ctx := e.tb.Context()
			must(e.tb, e.store.BeginTOTP(ctx, id, []byte("s")))
			_, err := e.store.EnableTOTP(ctx, id, []byte("s"), 1, [][]byte{{1}})
			must(e.tb, err)
			if !e.get(id).TwoFactor {
				e.tb.Fatal("two-factor is off")
			}
			got, err := e.svc.ResetTwoFactor(ctx, id)
			if got.TwoFactor {
				e.tb.Error("two-factor stayed on")
			}
			codes, cerr := e.store.UnusedRecoveryCodes(ctx, id)
			must(e.tb, cerr)
			if len(codes) != 0 {
				e.tb.Error("recovery codes stayed")
			}
			return err
		},
	}
	for name, act := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			a := e.user("alice")
			alive := e.signIn(a.ID)
			must(t, act(e, a.ID))
			if s, tok := alive(); s || !tok {
				t.Errorf("session %v, token %v; want only the session ended", s, tok)
			}
			if len(e.revoked) != 0 {
				t.Errorf("WithRevoke ran: %v", e.revoked)
			}
		})
	}
}

func TestRevokerFailureRollsBack(t *testing.T) {
	t.Parallel()
	fail := map[string]func(*env){
		"sessions": func(e *env) { e.failSessions.Store(true) },
		"tokens":   func(e *env) { e.failTokens.Store(true) },
		"revoke":   func(e *env) { e.failRevoke.Store(true) },
	}
	acts := map[string]func(e *env, id string) error{
		"disable": func(e *env, id string) error {
			return e.update(e.tb.Context(), id, sqlusers.Change{Disabled: new(true)})
		},
		"delete": func(e *env, id string) error { return e.deleteUser(e.tb.Context(), id) },
	}

	for who, set := range fail {
		for name, act := range acts {
			t.Run(who+"/"+name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				a := e.user("alice")
				alive := e.signIn(a.ID)
				set(e)
				before := e.dump()
				if err := act(e, a.ID); !errors.Is(err, errBoom) {
					t.Fatalf("error = %v", err)
				}
				if e.dump() != before {
					t.Error("database changed")
				}
				if s, tok := alive(); !s || !tok {
					t.Errorf("session %v, token %v; want both alive", s, tok)
				}
			})
		}
	}
	for name, act := range map[string]func(e *env, id string) error{
		"password": func(e *env, id string) error {
			return e.update(e.tb.Context(), id, sqlusers.Change{Password: new("another")})
		},
		"two-factor reset": func(e *env, id string) error {
			must(e.tb, e.store.BeginTOTP(e.tb.Context(), id, []byte("s")))
			e.failSessions.Store(true)
			_, err := e.svc.ResetTwoFactor(e.tb.Context(), id)
			return err
		},
	} {
		t.Run("sessions/"+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			a := e.user("alice")
			e.failSessions.Store(name == "password")
			if err := act(e, a.ID); !errors.Is(err, errBoom) {
				t.Fatalf("error = %v", err)
			}
			if e.get(a.ID).Version != a.Version {
				t.Error("version rose")
			}
		})
	}
}

func TestReloadFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	e.failReload.Store(true)
	check := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, sqlusers.ErrReload) || !errors.Is(err, errBoom) || apperr.CodeOf(err) != apperr.CodeInternal {
			t.Errorf("%s: %v", what, err)
		}
	}
	first, err := e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "root", Password: "secret"})
	check("CreateFirst", err)
	a, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice"})
	check("Create", err)
	g, err := e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "g"})
	must(t, err) // a group without members cannot change anyone's roles
	a, err = e.svc.Update(ctx, a.ID, sqlusers.Change{Roles: roles("viewer")}, a.Version)
	check("Update", err)
	g, err = e.svc.ChangeMembers(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}}, g.Version)
	check("ChangeMembers", err)
	g, err = e.svc.UpdateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles("editor")}, g.Version)
	check("UpdateGroup", err)
	if first.ID == "" || a.ID == "" || g.ID == "" || g.Members != 1 || !slices.Contains(e.get(a.ID).EffectiveRoles, "editor") {
		t.Errorf("saved objects: %+v %+v %+v", first, a, g)
	}
	check("DeleteGroup", e.deleteGroup(ctx, g.ID))
	check("Delete", e.deleteUser(ctx, a.ID))
	if _, err := e.svc.Get(ctx, a.ID); !errors.Is(err, sqlusers.ErrNotFound) {
		t.Errorf("deleted account: %v", err)
	}
}

// The reload does not stop when the request that made the change is gone.
func TestReloadIgnoresCancellation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.user("alice")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Without WithTokens and WithRevoke nothing but the sessions is revoked;
	// nil options are ignored.
	svc, err := sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions),
		sqlusers.WithRBAC(cancelOnReload{reloader{e}, cancel}), sqlusers.WithRevoke(nil), sqlusers.WithCaller(nil), nil)
	must(t, err)
	_, err = svc.Update(ctx, a.ID, sqlusers.Change{Roles: roles("viewer")}, a.Version)
	must(t, err)
	must(t, svc.Delete(t.Context(), a.ID, a.Version+1))
}

// cancelOnReload cancels the request just before the reload reads ctx.
type cancelOnReload struct {
	next   sqlusers.Reloader
	cancel context.CancelFunc
}

func (c cancelOnReload) Reload(ctx context.Context) error {
	c.cancel()
	return c.next.Reload(ctx)
}

func TestSSO(t *testing.T) {
	t.Parallel()
	const iss = "https://idp.example"
	e := newEnv(t)
	ctx := t.Context()
	e.user("root", "admin")
	claims := func(sub, preferred, name string) oidc.Claims {
		return oidc.Claims{Issuer: iss, Subject: sub, PreferredUsername: preferred, Name: name}
	}

	for i, c := range []struct{ preferred, want string }{
		{"Bob@example.com", "bob"},
		{"bob", "bob-2"},
		{"BOB", "bob-3"},
		{"Jane Doe", "jane-doe"},
		{" .x_ ", "user"},
		{"", "user-2"},
		{"Žofia.K", "ofia.k"},
		{strings.Repeat("a", 80), strings.Repeat("a", 64)},
		{strings.Repeat("a", 80), strings.Repeat("a", 62) + "-2"},
	} {
		u, err := e.store.CreateFederated(ctx, claims(string(rune('a'+i)), c.preferred, ""))
		must(t, err)
		if u.Username != c.want || u.DisplayName != c.want {
			t.Errorf("%q: username %q, display %q, want %q", c.preferred, u.Username, u.DisplayName, c.want)
		}
		a := e.get(u.ID)
		if !slices.Equal(a.Roles, []rbac.Role{"member"}) || a.HasPassword {
			t.Errorf("%q: %+v", c.preferred, a)
		}
	}

	u, err := e.store.CreateFederated(ctx, claims("x", "carol", " Carol C "))
	must(t, err)
	if u.DisplayName != "Carol C" {
		t.Errorf("display = %q", u.DisplayName)
	}
	again, err := e.store.CreateFederated(ctx, claims("x", "other", ""))
	must(t, err)
	if again.ID != u.ID {
		t.Error("one identity got two accounts")
	}

	// A disabled user signing in with SSO is refused.
	must(t, e.update(ctx, u.ID, sqlusers.Change{Disabled: new(true)}))
	if _, err := e.store.UserByIdentity(ctx, iss, "x"); !errors.Is(err, webapi.ErrNotFound) {
		t.Errorf("UserByIdentity: %v", err)
	}
	if _, err := e.store.CreateFederated(ctx, claims("x", "carol", "")); !errors.Is(err, webapi.ErrNotAllowed) {
		t.Errorf("CreateFederated: %v", err)
	}
	if err := e.store.LinkIdentity(ctx, u.ID, iss, "y"); !errors.Is(err, webapi.ErrNotFound) {
		t.Errorf("LinkIdentity to a disabled account: %v", err)
	}
	for name, err := range map[string]error{
		"federated without a subject": second(e.store.CreateFederated(ctx, claims("", "a", ""))),
		"link without an issuer":      e.store.LinkIdentity(ctx, u.ID, "", "y"),
	} {
		if !errors.Is(err, sqlusers.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"disable TOTP":     e.store.DisableTOTP(ctx, "usr_x"),
		"replace recovery": e.store.ReplaceRecoveryCodes(ctx, "usr_x", nil),
		"begin TOTP":       e.store.BeginTOTP(ctx, "usr_x", []byte("s")),
	} {
		if !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("%s of an unknown account: %v", name, err)
		}
	}
}

func TestSSOManyCollisions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.user("root", "admin")
	seen := map[string]bool{}
	for range 102 {
		u, err := e.store.CreateFederated(t.Context(), oidc.Claims{
			Issuer: "https://idp.example", Subject: e.newSubject(), PreferredUsername: strings.Repeat("n", 64),
		})
		must(t, err)
		if seen[u.Username] || len(u.Username) > 64 {
			t.Fatalf("username %q", u.Username)
		}
		seen[u.Username] = true
	}
}

type failingHasher struct {
	hash string
	err  error
}

func (h failingHasher) Hash(context.Context, string) (string, error) { return h.hash, h.err }

func TestPasswordErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.user("alice", "admin")
	hasher, err := password.New()
	must(t, err)
	cases := map[string]struct {
		hasher sqlusers.Hasher
		want   error
		code   apperr.Code
	}{
		"too short": {hasher, password.ErrTooShort, apperr.CodeInvalid},
		"no hasher": {nil, sqlusers.ErrInvalidOption, apperr.CodeInternal},
		"failed":    {failingHasher{err: errBoom}, errBoom, apperr.CodeInternal},
		"empty":     {failingHasher{}, sqlusers.ErrInvalidOption, apperr.CodeInternal},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := []sqlusers.ServiceOption{sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine)}
			if c.hasher != nil {
				opts = append(opts, sqlusers.WithHasher(c.hasher))
			}
			svc, err := sqlusers.NewService(e.store, policy(), opts...)
			must(t, err)
			ctx := t.Context()
			// CreateFirst hashes only while no account exists.
			empty, err := sqlusers.NewService(newEnv(t).store, policy(), opts...)
			must(t, err)
			for what, err := range map[string]error{
				"Create":      second(svc.Create(ctx, sqlusers.NewAccount{Username: "eve", Password: "x"})),
				"CreateFirst": second(empty.CreateFirst(ctx, sqlusers.NewAccount{Username: "eve", Password: "x"})),
				"Update":      second(svc.Update(ctx, a.ID, sqlusers.Change{Password: new("x")}, a.Version)),
			} {
				if !errors.Is(err, c.want) || apperr.CodeOf(err) != c.code {
					t.Errorf("%s: %v (%s)", what, err, apperr.CodeOf(err))
				}
			}
		})
	}
}

func TestCreateFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, err := e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "alice"})
	wantErr(t, err, sqlusers.ErrPasswordRequired, apperr.CodeInvalid)
	_, err = e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "a", Password: "secret"})
	wantErr(t, err, sqlusers.ErrInvalidUsername, apperr.CodeInvalid)
	g := e.group("g", []rbac.Role{"viewer"})
	// The caller is not looked at.
	a, err := e.svc.CreateFirst(as(ctx, "usr_x"), sqlusers.NewAccount{
		Username: "alice", Password: "secret", Roles: []rbac.Role{"viewer"}, Groups: []string{g.ID},
	})
	must(t, err)
	if !slices.Equal(a.Roles, []rbac.Role{"admin", "viewer"}) || len(a.Groups) != 1 || e.getGroup(g.ID).Version != g.Version+1 {
		t.Errorf("first account: %+v", a)
	}
	if !e.engine.HoldsRole([]string{a.ID}, domain, "admin") {
		t.Error("the engine was not reloaded")
	}
	_, err = e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "bob", Password: "secret"})
	wantErr(t, err, sqlusers.ErrUsersExist, apperr.CodeConflict)
}
