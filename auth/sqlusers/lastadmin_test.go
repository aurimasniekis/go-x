package sqlusers_test

import (
	"context"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

var adminRole = []rbac.Role{"admin"}

// adminDirect makes an administrator that holds the role itself.
func adminDirect(e *env) (sqlusers.Account, sqlusers.Group) {
	return e.user("alice", "admin"), sqlusers.Group{}
}

// adminByGroup makes an administrator that holds the role through a group.
func adminByGroup(e *env) (sqlusers.Account, sqlusers.Group) {
	a := e.user("alice")
	return a, e.group("admins", adminRole, a)
}

func adminBoth(e *env) (sqlusers.Account, sqlusers.Group) {
	a := e.user("alice", "admin")
	return a, e.group("admins", adminRole, a)
}

// TestLastAdministrator has one case per row of the paths that could lose the
// last usable administrator. Every case runs with the administrator alone and
// with other accounts that hold the role but cannot use it (row 8).
func TestLastAdministrator(t *testing.T) {
	t.Parallel()
	paths := []struct {
		name  string
		setup func(*env) (sqlusers.Account, sqlusers.Group)
		// asSelf also runs the case with the administrator as the caller.
		asSelf bool
		act    func(*env, context.Context, sqlusers.Account, sqlusers.Group) error
	}{
		{
			"1 remove the direct role", adminDirect, false,
			func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
				return e.update(ctx, a.ID, sqlusers.Change{Roles: roles()})
			},
		},
		{
			"2 leave the group", adminByGroup, false,
			func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
				return e.update(ctx, a.ID, sqlusers.Change{Groups: ids()})
			},
		},
		{
			"3 remove the role and leave the group", adminBoth, false,
			func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
				return e.update(ctx, a.ID, sqlusers.Change{Roles: roles(), Groups: ids()})
			},
		},
		{
			"4 disable", adminDirect, true,
			func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
				return e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)})
			},
		},
		{
			"5 delete", adminByGroup, true,
			func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
				return e.deleteUser(ctx, a.ID)
			},
		},
		{
			"6 remove the role from the group", adminByGroup, false,
			func(e *env, ctx context.Context, _ sqlusers.Account, g sqlusers.Group) error {
				return e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles()})
			},
		},
		{
			"6 delete the group", adminByGroup, false,
			func(e *env, ctx context.Context, _ sqlusers.Account, g sqlusers.Group) error {
				return e.deleteGroup(ctx, g.ID)
			},
		},
		{
			"7 remove the member", adminByGroup, false,
			func(e *env, ctx context.Context, a sqlusers.Account, g sqlusers.Group) error {
				return e.members(ctx, g.ID, sqlusers.MemberChange{Remove: []string{a.ID}})
			},
		},
	}
	others := map[string]func(*env){
		"alone": func(*env) {},
		"8 other administrator is disabled": func(e *env) {
			b := e.user("bob", "admin")
			must(e.tb, e.update(e.tb.Context(), b.ID, sqlusers.Change{Disabled: new(true)}))
		},
		"8 other administrator cannot sign in": func(e *env) {
			_, err := e.svc.Create(e.tb.Context(), sqlusers.NewAccount{Username: "carol", Roles: adminRole})
			must(e.tb, err)
		},
	}
	for _, p := range paths {
		for otherName, other := range others {
			t.Run(p.name+"/"+otherName, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				a, g := p.setup(e)
				other(e)
				e.signIn(a.ID)
				before := e.dump()
				wantErr(t, p.act(e, t.Context(), a, g), sqlusers.ErrLastAdmin, apperr.CodeConflict)
				if after := e.dump(); after != before {
					t.Errorf("database changed:\nbefore:\n%s\nafter:\n%s", before, after)
				}
				if p.asSelf {
					wantErr(t, p.act(e, as(t.Context(), a.ID), a, g), sqlusers.ErrLastAdmin, apperr.CodeConflict)
					if after := e.dump(); after != before {
						t.Errorf("database changed by the caller's own call")
					}
				}
			})
		}
	}
}

func TestLastAdministratorAllowed(t *testing.T) {
	t.Parallel()
	t.Run("3 removing only one source succeeds", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a, g := adminBoth(e)
		must(t, e.update(t.Context(), a.ID, sqlusers.Change{Roles: roles()}))
		must(t, e.update(t.Context(), a.ID, sqlusers.Change{Roles: roles("admin")}))
		must(t, e.update(t.Context(), a.ID, sqlusers.Change{Groups: ids()}))
		must(t, e.deleteGroup(t.Context(), g.ID))
	})
	t.Run("7 adding another in the same call succeeds", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a, g := adminByGroup(e)
		b := e.user("bob")
		must(t, e.members(t.Context(), g.ID, sqlusers.MemberChange{Add: []string{b.ID}, Remove: []string{a.ID}}))
	})
	t.Run("an SSO-only administrator counts", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.user("alice", "admin")
		e.sso("bob", "admin")
		must(t, e.deleteUser(t.Context(), a.ID))
	})
}

func TestLastSignInMethod(t *testing.T) {
	t.Parallel()
	t.Run("9 unlink", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.sso("alice", "admin")
		before := e.dump()
		err := e.store.UnlinkIdentity(t.Context(), a.ID, "https://idp.example", "alice")
		wantErr(t, err, webapi.ErrLastSignInMethod, apperr.CodeInternal)
		if e.dump() != before {
			t.Error("database changed")
		}
	})
	t.Run("10 empty password hash", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.user("alice", "admin")
		before := e.dump()
		ok, err := e.store.ReplacePasswordHash(t.Context(), a.ID, "hashed:pw-alice", "")
		if ok {
			t.Error("replaced")
		}
		wantErr(t, err, sqlusers.ErrPasswordRequired, apperr.CodeInvalid)
		if e.dump() != before {
			t.Error("database changed")
		}
	})
}

func TestFirstSSOVisitor(t *testing.T) {
	t.Parallel()
	e := newEnv(t) // row 11: no account exists
	before := e.dump()
	_, err := e.store.CreateFederated(t.Context(), oidc.Claims{Issuer: "https://idp.example", Subject: "1"})
	wantErr(t, err, webapi.ErrNotAllowed, apperr.CodeInternal)
	if e.dump() != before {
		t.Error("database changed")
	}
	a, err := e.svc.CreateFirst(t.Context(), sqlusers.NewAccount{Username: "alice", Password: "secret"})
	must(t, err)
	if len(a.Roles) != 1 || a.Roles[0] != "admin" {
		t.Errorf("roles = %v", a.Roles)
	}
}

// Row 13: Policy.Admin renamed in code.
func TestRenamedAdminRole(t *testing.T) {
	t.Parallel()
	old := newEnv(t)
	a := old.user("alice", "admin")
	p := policy()
	p.Admin, p.Roles = "root", append(p.Roles, "root")
	e := newEnvOn(t, old.db, p, storeOptions()...)

	_, err := e.svc.Create(as(t.Context(), a.ID), sqlusers.NewAccount{Username: "eve"})
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)

	// System calls still work, the old role can be kept or removed, and one
	// can appoint an administrator.
	b := e.user("bob", "member")
	must(t, e.update(t.Context(), b.ID, sqlusers.Change{Disabled: new(true)}))
	must(t, e.update(t.Context(), a.ID, sqlusers.Change{Roles: roles("admin", "root")}))
	_, err = e.svc.Create(as(t.Context(), a.ID), sqlusers.NewAccount{Username: "eve"})
	must(t, err)
	wantErr(t, e.deleteUser(t.Context(), a.ID), sqlusers.ErrLastAdmin, apperr.CodeConflict)
}
