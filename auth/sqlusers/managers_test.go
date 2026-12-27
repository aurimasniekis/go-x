package sqlusers_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
)

// managed is an env whose editors are managers, with accounts and groups that
// hold the administrator role in every way, and ones that do not.
type managed struct {
	*env

	// administrators, by the way they hold the role.
	admins map[string]sqlusers.Account
	// adminGroup holds the role and has a member; emptyGroup holds it and has
	// none.
	adminGroup, emptyGroup sqlusers.Group
	// manager holds editor directly. member is no administrator.
	manager, member sqlusers.Account
	// team holds viewer; an administrator and member are in it.
	team sqlusers.Group
}

func managerPolicy() sqlusers.Policy {
	p := policy()
	p.Managers = []rbac.Role{"editor"}
	return p
}

func newManaged(t *testing.T) *managed {
	t.Helper()
	e := newEnvOn(t, newDB(t), managerPolicy(), storeOptions()...)
	m := &managed{env: e, admins: map[string]sqlusers.Account{}}
	m.admins["direct"] = e.user("alice", "admin")
	m.admins["by group"] = e.user("bella")
	m.admins["sso"] = e.sso("cleo", "admin")
	off := e.user("dora", "admin")
	must(t, e.update(t.Context(), off.ID, sqlusers.Change{Disabled: new(true)}))
	m.admins["disabled"] = e.get(off.ID)
	m.adminGroup = e.group("admins", []rbac.Role{"admin"}, m.admins["by group"])
	m.admins["by group"] = e.get(m.admins["by group"].ID)
	m.emptyGroup = e.group("reserve", []rbac.Role{"admin", "viewer"})
	m.manager = e.user("mia", "editor")
	m.member = e.user("noa", "member")
	m.team = e.group("team", []rbac.Role{"viewer"}, m.admins["direct"], m.member)
	return m
}

// refused makes the call as the caller and requires ErrNotAdmin with nothing
// changed.
func (m *managed) refused(t *testing.T, caller sqlusers.Account, call func(ctx context.Context) error) {
	t.Helper()
	before := m.dump()
	wantErr(t, call(as(t.Context(), caller.ID)), sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	if after := m.dump(); after != before {
		t.Errorf("database changed:\n%s\nwas:\n%s", after, before)
	}
}

func TestManagersCannotTouchAdministrators(t *testing.T) {
	t.Parallel()
	onAccount := map[string]func(*managed, context.Context, sqlusers.Account) error{
		"password": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Password: new("pw-next")})
		},
		"email": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Email: new("x@example.com")})
		},
		"display name": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{DisplayName: new("X")})
		},
		"username": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Username: new("renamed")})
		},
		"invalid username": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Username: new("Not Valid")})
		},
		"nothing": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Roles: &a.Roles})
		},
		"disable": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)})
		},
		"enable": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Disabled: new(false)})
		},
		"roles": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Roles: roles("viewer")})
		},
		"groups": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.update(ctx, a.ID, sqlusers.Change{Groups: ids()})
		},
		"delete": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.deleteUser(ctx, a.ID)
		},
		"two-factor reset": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return errOnly(m.svc.ResetTwoFactor(ctx, a.ID))
		},
		"end access": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return errOnly(m.svc.ResetTwoFactor(ctx, a.ID, sqlusers.WithEndAccess()))
		},
		"add to a group": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.members(ctx, m.team.ID, sqlusers.MemberChange{Add: []string{a.ID}})
		},
		"remove from a group": func(m *managed, ctx context.Context, a sqlusers.Account) error {
			return m.members(ctx, m.team.ID, sqlusers.MemberChange{Remove: []string{m.member.ID, a.ID}})
		},
	}
	for _, how := range []string{"direct", "by group", "sso", "disabled"} {
		for name, call := range onAccount {
			t.Run(how+" "+name, func(t *testing.T) {
				t.Parallel()
				m := newManaged(t)
				a := m.admins[how]
				m.signIn(a.ID)
				m.refused(t, m.manager, func(ctx context.Context) error { return call(m, ctx, a) })
			})
		}
	}
}

func TestManagersCannotChangeWhoIsAdministrator(t *testing.T) {
	t.Parallel()
	create := func(in sqlusers.NewAccount) func(*managed, context.Context) error {
		return func(m *managed, ctx context.Context) error { return errOnly(m.svc.Create(ctx, in)) }
	}
	groupCases := map[string]func(*managed) sqlusers.Group{
		"with members":    func(m *managed) sqlusers.Group { return m.adminGroup },
		"without members": func(m *managed) sqlusers.Group { return m.emptyGroup },
	}
	calls := map[string]func(*managed, context.Context) error{
		"create with the role": create(sqlusers.NewAccount{Username: "eve", Password: "pw-eve", Roles: []rbac.Role{"admin"}}),
		"create in a group": func(m *managed, ctx context.Context) error {
			return create(sqlusers.NewAccount{Username: "eve", Groups: []string{m.adminGroup.ID}})(m, ctx)
		},
		"create in an empty group": func(m *managed, ctx context.Context) error {
			return create(sqlusers.NewAccount{Username: "eve", Groups: []string{m.emptyGroup.ID}})(m, ctx)
		},
		"give the role": func(m *managed, ctx context.Context) error {
			return m.update(ctx, m.member.ID, sqlusers.Change{Roles: roles("admin")})
		},
		"put in a group": func(m *managed, ctx context.Context) error {
			return m.update(ctx, m.member.ID, sqlusers.Change{Groups: ids(m.adminGroup.ID)})
		},
		"put in a group and disable": func(m *managed, ctx context.Context) error {
			return m.update(ctx, m.member.ID, sqlusers.Change{Groups: ids(m.emptyGroup.ID), Disabled: new(true)})
		},
		"give a group the role": func(m *managed, ctx context.Context) error {
			return m.updateGroup(ctx, m.team.ID, sqlusers.GroupChange{Roles: roles("admin", "viewer")})
		},
		"new group with the role": func(m *managed, ctx context.Context) error {
			return errOnly(m.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "more", Roles: []rbac.Role{"admin"}}))
		},
		// The manager's own account is no exception.
		"take the role": func(m *managed, ctx context.Context) error {
			return m.update(ctx, m.manager.ID, sqlusers.Change{Roles: roles("admin", "editor")})
		},
		"join a group": func(m *managed, ctx context.Context) error {
			return m.members(ctx, m.adminGroup.ID, sqlusers.MemberChange{Add: []string{m.manager.ID}})
		},
	}
	for name, group := range groupCases {
		calls["add a member to a group "+name] = func(m *managed, ctx context.Context) error {
			return m.members(ctx, group(m).ID, sqlusers.MemberChange{Add: []string{m.member.ID}})
		}
		calls["rename a group "+name] = func(m *managed, ctx context.Context) error {
			return m.updateGroup(ctx, group(m).ID, sqlusers.GroupChange{Name: new("renamed")})
		}
		calls["take the role from a group "+name] = func(m *managed, ctx context.Context) error {
			return m.updateGroup(ctx, group(m).ID, sqlusers.GroupChange{Roles: roles()})
		}
		calls["delete a group "+name] = func(m *managed, ctx context.Context) error {
			return m.deleteGroup(ctx, group(m).ID)
		}
	}
	calls["remove a member"] = func(m *managed, ctx context.Context) error {
		return m.members(ctx, m.adminGroup.ID, sqlusers.MemberChange{Remove: []string{m.admins["by group"].ID}})
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newManaged(t)
			m.refused(t, m.manager, func(ctx context.Context) error { return call(m, ctx) })
		})
	}
}

// A manager through a group administers everything else.
func TestManagersCannotDeleteTheLastAccount(t *testing.T) {
	t.Parallel()
	e := newEnvOn(t, newDB(t), managerPolicy(), storeOptions()...)
	manager := e.user("mia", "editor")
	other := e.user("noa", "member")
	ctx := as(t.Context(), manager.ID)
	must(t, e.deleteUser(ctx, other.ID))

	before := e.dump()
	wantErr(t, e.deleteUser(ctx, manager.ID), sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	if after := e.dump(); after != before {
		t.Errorf("database changed:\n%s\nwas:\n%s", after, before)
	}
	// A system call may.
	must(t, e.deleteUser(t.Context(), manager.ID))
}

func TestManagers(t *testing.T) {
	t.Parallel()
	m := newManaged(t)
	lead := m.user("lea")
	m.group("leads", []rbac.Role{"editor"}, lead)
	ctx := as(t.Context(), lead.ID)

	a, err := m.svc.Create(ctx, sqlusers.NewAccount{Username: "finn", Password: "pw-finn", Roles: []rbac.Role{"editor"}})
	must(t, err)
	must(t, m.update(ctx, a.ID, sqlusers.Change{Password: new("pw-next"), Roles: roles("member", "viewer"), Email: new("f@example.com")}))
	must(t, errOnly(m.svc.ResetTwoFactor(ctx, a.ID)))
	g, err := m.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "crew", Roles: []rbac.Role{"editor"}})
	must(t, err)
	must(t, m.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}}))
	must(t, m.updateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles("viewer")}))
	must(t, m.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	must(t, m.deleteGroup(ctx, g.ID))
	must(t, m.deleteUser(ctx, a.ID))
	// Another manager, and a group an administrator is in.
	must(t, m.update(ctx, m.manager.ID, sqlusers.Change{Password: new("pw-next")}))
	must(t, m.updateGroup(ctx, m.team.ID, sqlusers.GroupChange{Roles: roles("member", "viewer")}))
	must(t, m.members(ctx, m.team.ID, sqlusers.MemberChange{Remove: []string{m.member.ID}}))

	// Their own roles stay, and their own profile is theirs to edit.
	wantErr(t, m.update(ctx, lead.ID, sqlusers.Change{Roles: roles("viewer")}), sqlusers.ErrOwnRole, apperr.CodeForbidden)
	must(t, m.update(ctx, lead.ID, sqlusers.Change{DisplayName: new("Lea")}))

	// A disabled manager is refused.
	must(t, m.update(t.Context(), lead.ID, sqlusers.Change{Disabled: new(true)}))
	wantErr(t, m.update(ctx, m.member.ID, sqlusers.Change{Roles: roles()}), sqlusers.ErrNotAdmin, apperr.CodeForbidden)
}

// Profile updates are left to the route guard, except those of another
// account that is an administrator.
func TestManagersProfiles(t *testing.T) {
	t.Parallel()
	m := newManaged(t)
	admin := m.admins["direct"]
	profile := sqlusers.Change{DisplayName: new("New")}

	// A member is neither administrator nor manager.
	must(t, m.update(as(t.Context(), m.member.ID), m.manager.ID, profile))
	must(t, m.update(as(t.Context(), m.member.ID), m.member.ID, profile))
	m.refused(t, m.member, func(ctx context.Context) error { return m.update(ctx, admin.ID, profile) })
	wantErr(t, m.update(as(t.Context(), ""), admin.ID, profile), sqlusers.ErrNotAdmin, apperr.CodeForbidden)

	must(t, m.update(as(t.Context(), admin.ID), m.admins["by group"].ID, profile))
	must(t, m.update(as(t.Context(), admin.ID), admin.ID, profile))
	// System calls are not restricted.
	must(t, m.update(t.Context(), admin.ID, sqlusers.Change{DisplayName: new("System")}))
}

// An administrator who also holds a manager role stays an administrator.
func TestManagersWhoAreAdministrators(t *testing.T) {
	t.Parallel()
	m := newManaged(t)
	both := m.user("gwen", "admin", "editor")
	ctx := as(t.Context(), both.ID)
	must(t, m.update(ctx, m.admins["direct"].ID, sqlusers.Change{Password: new("pw-next")}))
	must(t, m.update(ctx, m.member.ID, sqlusers.Change{Roles: roles("admin")}))
}

func TestPolicyManagers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := policy()
	p.Managers = []rbac.Role{"editor", "root"}
	_, err := sqlusers.NewService(e.store, p, sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine))
	if !errors.Is(err, sqlusers.ErrInvalidOption) {
		t.Errorf("error = %v", err)
	}

	// NewService keeps a copy.
	p.Managers = []rbac.Role{"editor"}
	svc, err := sqlusers.NewService(e.store, p, sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine),
		sqlusers.WithCaller(callerFrom))
	must(t, err)
	a := e.user("vera", "viewer")
	p.Managers = slices.Replace(p.Managers, 0, 1, rbac.Role("viewer"))
	_, err = svc.CreateGroup(as(t.Context(), a.ID), sqlusers.NewGroup{Name: "team"})
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
}
