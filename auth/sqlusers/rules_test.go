package sqlusers_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
)

func TestOwnRoles(t *testing.T) {
	t.Parallel()
	// The caller is an administrator by the group "admins" and directly, and
	// an editor by the group "editors".
	type fix struct {
		me, other       sqlusers.Account
		admins, editors sqlusers.Group
		viewers, same   sqlusers.Group
	}
	setup := func(e *env) fix {
		var f fix
		f.me, f.other = e.user("alice", "admin"), e.user("bob", "admin")
		f.admins = e.group("admins", adminRole, f.me)
		f.editors = e.group("editors", []rbac.Role{"editor"}, f.me)
		f.viewers = e.group("viewers", []rbac.Role{"viewer"})
		f.same = e.group("same", []rbac.Role{"editor"})
		return f
	}
	type act func(e *env, ctx context.Context, f fix) error
	refused := map[string]act{
		"add a role to oneself": func(e *env, ctx context.Context, f fix) error {
			return e.update(ctx, f.me.ID, sqlusers.Change{Roles: roles("admin", "viewer")})
		},
		"join a group with a new role": func(e *env, ctx context.Context, f fix) error {
			return e.update(ctx, f.me.ID, sqlusers.Change{Groups: ids(f.admins.ID, f.editors.ID, f.viewers.ID)})
		},
		"leave the only group with a role": func(e *env, ctx context.Context, f fix) error {
			return e.update(ctx, f.me.ID, sqlusers.Change{Groups: ids(f.admins.ID)})
		},
		"add a role to one's group": func(e *env, ctx context.Context, f fix) error {
			return e.updateGroup(ctx, f.editors.ID, sqlusers.GroupChange{Roles: roles("editor", "viewer")})
		},
		"remove the role of one's group": func(e *env, ctx context.Context, f fix) error {
			return e.updateGroup(ctx, f.editors.ID, sqlusers.GroupChange{Roles: roles()})
		},
		"add oneself to a group": func(e *env, ctx context.Context, f fix) error {
			return e.members(ctx, f.viewers.ID, sqlusers.MemberChange{Add: []string{f.me.ID}})
		},
		"remove oneself from a group": func(e *env, ctx context.Context, f fix) error {
			return e.members(ctx, f.editors.ID, sqlusers.MemberChange{Remove: []string{f.me.ID}})
		},
		"delete one's group": func(e *env, ctx context.Context, f fix) error {
			return e.deleteGroup(ctx, f.editors.ID)
		},
		"disable oneself and change roles": func(e *env, ctx context.Context, f fix) error {
			return e.update(ctx, f.me.ID, sqlusers.Change{Disabled: new(true), Roles: roles("viewer")})
		},
	}
	allowed := map[string]act{
		"remove a role held another way": func(e *env, ctx context.Context, f fix) error {
			return e.update(ctx, f.me.ID, sqlusers.Change{Roles: roles()})
		},
		"rename one's group": func(e *env, ctx context.Context, f fix) error {
			return e.updateGroup(ctx, f.editors.ID, sqlusers.GroupChange{Name: new("writers")})
		},
		"add a role one already holds": func(e *env, ctx context.Context, f fix) error {
			return e.updateGroup(ctx, f.editors.ID, sqlusers.GroupChange{Roles: roles("editor", "admin")})
		},
		"join a group that gives nothing new": func(e *env, ctx context.Context, f fix) error {
			return e.members(ctx, f.same.ID, sqlusers.MemberChange{Add: []string{f.me.ID}})
		},
		"disable oneself": func(e *env, ctx context.Context, f fix) error {
			return e.update(ctx, f.me.ID, sqlusers.Change{Disabled: new(true)})
		},
		"delete oneself": func(e *env, ctx context.Context, f fix) error {
			return e.deleteUser(ctx, f.me.ID)
		},
	}
	for name, fn := range refused {
		t.Run("refused/"+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			f := setup(e)
			before := e.dump()
			wantErr(t, fn(e, as(t.Context(), f.me.ID), f), sqlusers.ErrOwnRole, apperr.CodeForbidden)
			if e.dump() != before {
				t.Error("database changed")
			}
		})
	}
	for name, fn := range allowed {
		t.Run("allowed/"+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			f := setup(e)
			must(t, fn(e, as(t.Context(), f.me.ID), f))
		})
	}
}

func TestCallers(t *testing.T) {
	t.Parallel()
	writes := map[string]func(e *env, ctx context.Context, target sqlusers.Account, g sqlusers.Group) error{
		"Create": func(e *env, ctx context.Context, _ sqlusers.Account, _ sqlusers.Group) error {
			_, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "eve"})
			return err
		},
		"Update": func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
			return e.update(ctx, a.ID, sqlusers.Change{Username: new("eve")})
		},
		"Update profile and more": func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
			return e.update(ctx, a.ID, sqlusers.Change{DisplayName: new("Eve"), Password: new("secret")})
		},
		"Update nothing": func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
			return e.update(ctx, a.ID, sqlusers.Change{})
		},
		"Delete": func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
			return e.deleteUser(ctx, a.ID)
		},
		"ResetTwoFactor": func(e *env, ctx context.Context, a sqlusers.Account, _ sqlusers.Group) error {
			_, err := e.svc.ResetTwoFactor(ctx, a.ID)
			return err
		},
		"CreateGroup": func(e *env, ctx context.Context, _ sqlusers.Account, _ sqlusers.Group) error {
			_, err := e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "more"})
			return err
		},
		"UpdateGroup": func(e *env, ctx context.Context, _ sqlusers.Account, g sqlusers.Group) error {
			return e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Name: new("more")})
		},
		"ChangeMembers into the administrators": func(e *env, ctx context.Context, a sqlusers.Account, g sqlusers.Group) error {
			return e.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}})
		},
		"DeleteGroup": func(e *env, ctx context.Context, _ sqlusers.Account, g sqlusers.Group) error {
			return e.deleteGroup(ctx, g.ID)
		},
	}
	callers := map[string]func(e *env) string{
		"member":  func(e *env) string { return e.user("mallory", "member").ID },
		"unknown": func(*env) string { return "usr_nobody" },
		"empty":   func(*env) string { return "" },
		"disabled administrator": func(e *env) string {
			a := e.user("mallory", "admin")
			must(e.tb, e.update(e.tb.Context(), a.ID, sqlusers.Change{Disabled: new(true)}))
			return a.ID
		},
		// The engine still has the old grants.
		"demoted administrator": func(e *env) string {
			a := e.user("mallory", "admin")
			e.failReload.Store(true)
			err := e.update(e.tb.Context(), a.ID, sqlusers.Change{Roles: roles()})
			if !errors.Is(err, sqlusers.ErrReload) || !e.engine.HoldsRole([]string{a.ID}, domain, "admin") {
				e.tb.Fatalf("setup: %v", err)
			}
			return a.ID
		},
	}
	for who, caller := range callers {
		for name, fn := range writes {
			t.Run(who+"/"+name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				e.user("root", "admin")
				target := e.user("bob")
				g := e.group("admins", adminRole)
				ctx := as(t.Context(), caller(e))
				before := e.dump()
				wantErr(t, fn(e, ctx, target, g), sqlusers.ErrNotAdmin, apperr.CodeForbidden)
				if e.dump() != before {
					t.Error("database changed")
				}
			})
		}
	}
	t.Run("profile fields are left to the route guard", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		a := e.user("bob", "member")
		must(t, e.update(as(t.Context(), a.ID), a.ID, sqlusers.Change{DisplayName: new(" Bob "), Email: new("bob@Example.COM")}))
		if got := e.get(a.ID); got.DisplayName != "Bob" || got.Email != "bob@example.com" {
			t.Errorf("got %q %q", got.DisplayName, got.Email)
		}
	})
}

func TestRolesAndGroups(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice", "viewer", "viewer")
	g1 := e.group("Zulu", []rbac.Role{"viewer", "editor"}, a)
	g2 := e.group("alpha", []rbac.Role{"viewer"}, a)
	empty := e.group("empty", nil, a)

	check := func(wantEffective ...rbac.Role) {
		t.Helper()
		got := e.current(ctx, a.ID)
		if !slices.Equal(got.EffectiveRoles, wantEffective) {
			t.Errorf("EffectiveRoles = %v, want %v", got.EffectiveRoles, wantEffective)
		}
		if in := e.engine.RolesIn(a.ID, domain); !slices.Equal(in, wantEffective) {
			t.Errorf("RolesIn = %v, want %v", in, wantEffective)
		}
		grants, err := e.store.LoadGrants(ctx)
		must(t, err)
		var loaded []rbac.Role
		for _, g := range grants {
			if g.Subject == a.ID && g.Domain == domain {
				loaded = append(loaded, g.Role)
			}
		}
		if !slices.Equal(loaded, wantEffective) {
			t.Errorf("LoadGrants = %v, want %v", loaded, wantEffective)
		}
	}
	check("editor", "viewer")
	got := e.get(a.ID)
	var names []string
	for _, g := range got.Groups {
		names = append(names, g.Name)
	}
	if !slices.Equal(names, []string{"alpha", "empty", "Zulu"}) || got.Groups[1].Roles == nil ||
		!slices.Equal(got.Groups[2].Roles, []rbac.Role{"editor", "viewer"}) {
		t.Errorf("groups = %+v", got.Groups)
	}

	// The role survives losing one source after another.
	must(t, e.update(ctx, a.ID, sqlusers.Change{Roles: roles()}))
	check("editor", "viewer")
	must(t, e.updateGroup(ctx, g1.ID, sqlusers.GroupChange{Roles: roles("editor")}))
	check("editor", "viewer")
	must(t, e.members(ctx, g2.ID, sqlusers.MemberChange{Remove: []string{a.ID}}))
	check("editor")
	must(t, e.members(ctx, g2.ID, sqlusers.MemberChange{Add: []string{a.ID}}))
	check("editor", "viewer")
	must(t, e.deleteGroup(ctx, g1.ID))
	check("viewer")
	must(t, e.deleteGroup(ctx, empty.ID))
	must(t, e.update(ctx, a.ID, sqlusers.Change{Groups: ids()}))
	check()
	if got := e.get(a.ID); got.Roles == nil || got.Groups == nil || got.EffectiveRoles == nil {
		t.Errorf("nil slices: %+v", got)
	}
}

func TestInput(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice", "admin")
	b := e.user("bob")
	g := e.group("Admins", adminRole)

	create := func(in sqlusers.NewAccount) error {
		_, err := e.svc.Create(ctx, in)
		return err
	}
	group := func(in sqlusers.NewGroup) error {
		_, err := e.svc.CreateGroup(ctx, in)
		return err
	}
	type result struct {
		err  error
		want error
		code apperr.Code
	}
	invalid := func(err, want error) result { return result{err, want, apperr.CodeInvalid} }
	missing := func(err error) result { return result{err, sqlusers.ErrNotFound, apperr.CodeNotFound} }
	cases := map[string]result{
		"username too short":   invalid(create(sqlusers.NewAccount{Username: "a"}), sqlusers.ErrInvalidUsername),
		"username with space":  invalid(create(sqlusers.NewAccount{Username: "a b"}), sqlusers.ErrInvalidUsername),
		"username kelvin":      invalid(create(sqlusers.NewAccount{Username: "\xe2\x84\xaaelvin"}), sqlusers.ErrInvalidUsername),
		"username is address":  invalid(create(sqlusers.NewAccount{Username: "a@b.c"}), sqlusers.ErrInvalidUsername),
		"username taken":       {create(sqlusers.NewAccount{Username: " ALICE "}), sqlusers.ErrUsernameTaken, apperr.CodeAlreadyExists},
		"rename to taken":      {e.update(ctx, b.ID, sqlusers.Change{Username: new("Alice")}), sqlusers.ErrUsernameTaken, apperr.CodeAlreadyExists},
		"rename invalid":       invalid(e.update(ctx, b.ID, sqlusers.Change{Username: new("")}), sqlusers.ErrInvalidUsername),
		"update email":         invalid(e.update(ctx, b.ID, sqlusers.Change{Email: new("x")}), sqlusers.ErrInvalidEmail),
		"unknown role":         invalid(create(sqlusers.NewAccount{Username: "eve", Roles: []rbac.Role{"root"}}), sqlusers.ErrUnknownRole),
		"empty role":           invalid(create(sqlusers.NewAccount{Username: "eve", Roles: []rbac.Role{""}}), sqlusers.ErrUnknownRole),
		"update unknown role":  invalid(e.update(ctx, b.ID, sqlusers.Change{Roles: roles("root")}), sqlusers.ErrUnknownRole),
		"unknown group":        missing(create(sqlusers.NewAccount{Username: "eve", Groups: []string{"grp_x"}})),
		"update unknown group": missing(e.update(ctx, b.ID, sqlusers.Change{Groups: ids("grp_x")})),
		"empty password":       invalid(e.update(ctx, a.ID, sqlusers.Change{Password: new("")}), sqlusers.ErrPasswordRequired),
		"group name empty":     invalid(group(sqlusers.NewGroup{Name: "  "}), sqlusers.ErrInvalidGroupName),
		"group name long":      invalid(group(sqlusers.NewGroup{Name: strings.Repeat("é", 65)}), sqlusers.ErrInvalidGroupName),
		"group name control":   invalid(group(sqlusers.NewGroup{Name: "a\nb"}), sqlusers.ErrInvalidGroupName),
		"group name taken":     {group(sqlusers.NewGroup{Name: "ADMINS"}), sqlusers.ErrGroupNameTaken, apperr.CodeAlreadyExists},
		"group unknown role":   invalid(group(sqlusers.NewGroup{Name: "x", Roles: []rbac.Role{"root"}}), sqlusers.ErrUnknownRole),
		"group update name":    invalid(e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Name: new("")}), sqlusers.ErrInvalidGroupName),
		"group update role":    invalid(e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles("root")}), sqlusers.ErrUnknownRole),
		"add unknown account":  missing(e.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{"usr_x"}})),
		"remove unknown":       missing(e.members(ctx, g.ID, sqlusers.MemberChange{Remove: []string{"usr_x"}})),
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantErr(t, c.err, c.want, c.code)
		})
	}
	err := e.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}, Remove: []string{a.ID}})
	if apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("add and remove: %v", err)
	}
	// A 64 character name, counted in characters, is fine.
	must(t, group(sqlusers.NewGroup{Name: strings.Repeat("é", 64)}))
}

// A role that left the policy can be kept where it already is.
func TestRemovedRoleCanStay(t *testing.T) {
	t.Parallel()
	old := newEnv(t)
	old.user("root", "admin")
	a := old.user("alice", "editor")
	g := old.group("editors", []rbac.Role{"editor"})
	p := policy()
	p.Roles = []rbac.Role{"admin", "member", "viewer"}
	e := newEnvOn(t, old.db, p, storeOptions()...)
	ctx := t.Context()
	must(t, e.update(ctx, a.ID, sqlusers.Change{Roles: roles("editor", "viewer")}))
	must(t, e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles("editor", "viewer")}))
	must(t, e.update(ctx, a.ID, sqlusers.Change{Roles: roles("viewer")}))
	wantErr(t, e.update(ctx, a.ID, sqlusers.Change{Roles: roles("editor")}), sqlusers.ErrUnknownRole, apperr.CodeInvalid)
}

func TestVersions(t *testing.T) {
	t.Parallel()
	type state struct{ a, b, g, h int64 }
	// alice and bob are accounts, g has alice as a member, h is empty.
	cases := []struct {
		name string
		act  func(e *env, a, b sqlusers.Account, g, h sqlusers.Group) error
		rise state
	}{
		{"account fields", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			return e.update(e.tb.Context(), a.ID, sqlusers.Change{DisplayName: new("A")})
		}, state{a: 1}},
		{"direct roles", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			return e.update(e.tb.Context(), a.ID, sqlusers.Change{Roles: roles("viewer")})
		}, state{a: 1}},
		{"disabled", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			return e.update(e.tb.Context(), a.ID, sqlusers.Change{Disabled: new(true)})
		}, state{a: 1}},
		{"password", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			return e.update(e.tb.Context(), a.ID, sqlusers.Change{Password: new("another")})
		}, state{a: 1}},
		{"two-factor reset", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			must(e.tb, e.store.BeginTOTP(e.tb.Context(), a.ID, []byte("s")))
			_, err := e.svc.ResetTwoFactor(e.tb.Context(), a.ID)
			return err
		}, state{a: 1}},
		{"join from the account", func(e *env, a, _ sqlusers.Account, g, h sqlusers.Group) error {
			return e.update(e.tb.Context(), a.ID, sqlusers.Change{Groups: ids(g.ID, h.ID)})
		}, state{a: 1, h: 1}},
		{"move from the account", func(e *env, a, _ sqlusers.Account, _, h sqlusers.Group) error {
			return e.update(e.tb.Context(), a.ID, sqlusers.Change{Groups: ids(h.ID), Roles: roles("viewer")})
		}, state{a: 1, g: 1, h: 1}},
		{"members from the group", func(e *env, a, b sqlusers.Account, g, _ sqlusers.Group) error {
			return e.members(e.tb.Context(), g.ID, sqlusers.MemberChange{Add: []string{b.ID}, Remove: []string{a.ID}})
		}, state{a: 1, b: 1, g: 1}},
		{"create with a group", func(e *env, _, _ sqlusers.Account, _, h sqlusers.Group) error {
			_, err := e.svc.Create(e.tb.Context(), sqlusers.NewAccount{Username: "carol", Groups: []string{h.ID}})
			return err
		}, state{h: 1}},
		{"group name", func(e *env, _, _ sqlusers.Account, g, _ sqlusers.Group) error {
			return e.updateGroup(e.tb.Context(), g.ID, sqlusers.GroupChange{Name: new("G2")})
		}, state{g: 1}},
		{"group description and roles", func(e *env, _, _ sqlusers.Account, g, _ sqlusers.Group) error {
			return e.updateGroup(e.tb.Context(), g.ID, sqlusers.GroupChange{Description: new("d"), Roles: roles("editor")})
		}, state{g: 1}},
		{"group deleted", func(e *env, _, _ sqlusers.Account, g, _ sqlusers.Group) error {
			return e.deleteGroup(e.tb.Context(), g.ID)
		}, state{a: 1}},
		{"account deleted", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			return e.deleteUser(e.tb.Context(), a.ID)
		}, state{g: 1}},
		{"sign-in writes", func(e *env, a, _ sqlusers.Account, _, _ sqlusers.Group) error {
			ctx := e.tb.Context()
			if _, err := e.store.ReplacePasswordHash(ctx, a.ID, "hashed:pw-alice", "rehashed"); err != nil {
				return err
			}
			if err := e.store.BeginTOTP(ctx, a.ID, []byte("s")); err != nil {
				return err
			}
			if _, err := e.store.EnableTOTP(ctx, a.ID, []byte("s"), 1, [][]byte{{1}}); err != nil {
				return err
			}
			if _, err := e.store.AdvanceTOTPStep(ctx, a.ID, 1, 2); err != nil {
				return err
			}
			codes, err := e.store.UnusedRecoveryCodes(ctx, a.ID)
			if err != nil {
				return err
			}
			_, err = e.store.UseRecoveryCode(ctx, a.ID, codes[0].ID, codes[0].Digest)
			return err
		}, state{}},
		{"calls that change nothing", func(e *env, a, b sqlusers.Account, g, h sqlusers.Group) error {
			ctx := e.tb.Context()
			_, reset := e.svc.ResetTwoFactor(ctx, a.ID)
			return errors.Join(reset,
				e.update(ctx, a.ID, sqlusers.Change{
					Username: new("ALICE"), DisplayName: new(""), Email: new(""), Roles: roles(), Groups: ids(g.ID), Disabled: new(false),
				}),
				e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Name: new("g"), Description: new(""), Roles: roles("viewer")}),
				e.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}, Remove: []string{b.ID}}),
				e.members(ctx, h.ID, sqlusers.MemberChange{}),
			)
		}, state{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			a, b := e.user("alice"), e.user("bob")
			g := e.group("g", []rbac.Role{"viewer"}, a)
			h := e.group("h", nil)
			a = e.get(a.ID)
			must(t, c.act(e, a, b, g, h))
			check := func(what string, have, was, rise int64) {
				if have != was+rise {
					t.Errorf("%s version = %d, want %d", what, have, was+rise)
				}
			}
			if got, err := e.svc.Get(t.Context(), a.ID); err == nil {
				check("alice", got.Version, a.Version, c.rise.a)
			}
			check("bob", e.get(b.ID).Version, b.Version, c.rise.b)
			if got, err := e.svc.Group(t.Context(), g.ID); err == nil {
				check("g", got.Version, g.Version, c.rise.g)
			}
			check("h", e.getGroup(h.ID).Version, h.Version, c.rise.h)
		})
	}
}

func TestStaleVersions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice")
	g := e.group("g", nil)
	_, err := e.svc.ChangeMembers(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}}, g.Version)
	must(t, err)

	// A form loaded before the change from the group cannot undo it.
	_, err = e.svc.Update(ctx, a.ID, sqlusers.Change{Groups: ids()}, a.Version)
	wantErr(t, err, sqlusers.ErrVersion, apperr.CodePrecondition)
	// Nor the reverse.
	g = e.getGroup(g.ID)
	must(t, e.update(ctx, a.ID, sqlusers.Change{Groups: ids()}))
	_, err = e.svc.ChangeMembers(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}}, g.Version)
	wantErr(t, err, sqlusers.ErrVersion, apperr.CodePrecondition)
	// A no-op call still checks.
	_, err = e.svc.Update(ctx, a.ID, sqlusers.Change{}, a.Version)
	wantErr(t, err, sqlusers.ErrVersion, apperr.CodePrecondition)

	for name, err := range map[string]error{
		"Update":      second(e.svc.Update(ctx, a.ID, sqlusers.Change{}, 0)),
		"Delete":      e.svc.Delete(ctx, a.ID, 0),
		"UpdateGroup": second(e.svc.UpdateGroup(ctx, g.ID, sqlusers.GroupChange{}, 0)),
		"DeleteGroup": e.svc.DeleteGroup(ctx, g.ID, 0),
	} {
		if !errors.Is(err, sqlusers.ErrVersion) || apperr.CodeOf(err) != apperr.CodePreconditionRequired {
			t.Errorf("%s without a version: %v", name, err)
		}
	}
	// Not found comes before the version.
	for name, err := range map[string]error{
		"Get":            second(e.svc.Get(ctx, "usr_x")),
		"Update":         second(e.svc.Update(ctx, "usr_x", sqlusers.Change{}, 0)),
		"Delete":         e.svc.Delete(ctx, "usr_x", 0),
		"ResetTwoFactor": second(e.svc.ResetTwoFactor(ctx, "usr_x")),
		"Group":          second(e.svc.Group(ctx, "grp_x")),
		"empty Group":    second(e.svc.Group(ctx, "")),
		"UpdateGroup":    second(e.svc.UpdateGroup(ctx, "grp_x", sqlusers.GroupChange{}, 0)),
		"ChangeMembers":  second(e.svc.ChangeMembers(ctx, "grp_x", sqlusers.MemberChange{}, 0)),
		"DeleteGroup":    e.svc.DeleteGroup(ctx, "grp_x", 0),
		"List":           second(e.svc.List(ctx, sqlusers.Filter{GroupID: "grp_x"})),
	} {
		if !errors.Is(err, sqlusers.ErrNotFound) || apperr.CodeOf(err) != apperr.CodeNotFound {
			t.Errorf("%s of a missing object: %v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

func TestList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	if has, err := e.svc.HasUsers(ctx); has || err != nil {
		t.Fatalf("HasUsers = %v, %v", has, err)
	}
	if list, err := e.svc.List(ctx, sqlusers.Filter{}); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}
	if groups, err := e.svc.Groups(ctx); err != nil || groups == nil {
		t.Fatalf("empty groups = %v, %v", groups, err)
	}
	c, a, b := e.user("carol"), e.user("alice", "viewer"), e.user("bob")
	g := e.group("b-group", []rbac.Role{"editor"}, c, a)
	e.group("A-group", nil)
	must(t, e.update(ctx, c.ID, sqlusers.Change{Disabled: new(true)}))
	if has, err := e.svc.HasUsers(ctx); !has || err != nil {
		t.Fatalf("HasUsers = %v, %v", has, err)
	}
	names := func(f sqlusers.Filter) []string {
		t.Helper()
		list, err := e.svc.List(ctx, f)
		must(t, err)
		var out []string
		for _, u := range list {
			out = append(out, u.Username)
		}
		return out
	}
	for _, c := range []struct {
		f    sqlusers.Filter
		want []string
	}{
		{sqlusers.Filter{}, []string{"alice", "bob", "carol"}},
		{sqlusers.Filter{Limit: 2}, []string{"alice", "bob"}},
		{sqlusers.Filter{After: "bob", Limit: 5000}, []string{"carol"}},
		{sqlusers.Filter{GroupID: g.ID}, []string{"alice", "carol"}},
		{sqlusers.Filter{GroupID: g.ID, After: "alice"}, []string{"carol"}},
	} {
		if got := names(c.f); !slices.Equal(got, c.want) {
			t.Errorf("List(%+v) = %v, want %v", c.f, got, c.want)
		}
	}
	list, err := e.svc.List(ctx, sqlusers.Filter{})
	must(t, err)
	if !slices.Equal(list[0].EffectiveRoles, []rbac.Role{"editor", "viewer"}) || list[1].ID != b.ID ||
		len(list[1].Groups) != 0 || !list[2].Disabled {
		t.Errorf("list = %+v", list)
	}
	groups, err := e.svc.Groups(ctx)
	must(t, err)
	if len(groups) != 2 || groups[0].Name != "A-group" || groups[0].Roles == nil || groups[1].Members != 2 ||
		!slices.Equal(groups[1].Roles, []rbac.Role{"editor"}) {
		t.Errorf("groups = %+v", groups)
	}
}
