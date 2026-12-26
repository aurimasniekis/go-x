package sqlusers_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
)

// together releases the calls at once and returns their errors.
func together(calls ...func() error) []error {
	errs := make([]error, len(calls))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() {
			<-start
			errs[i] = call()
		})
	}
	close(start)
	wg.Wait()
	return errs
}

// oneRefused checks that exactly one of the two calls succeeded and the other
// got want.
func oneRefused(t *testing.T, errs []error, want error) {
	t.Helper()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), want) {
		t.Fatalf("errors = %v, want one nil and one %v", errs, want)
	}
}

func usableAdmins(e *env) int {
	e.tb.Helper()
	list, err := e.svc.List(e.tb.Context(), sqlusers.Filter{})
	must(e.tb, err)
	n := 0
	for i := range list {
		a := &list[i]
		for _, r := range a.EffectiveRoles {
			if r == "admin" && !a.Disabled && a.HasPassword {
				n++
			}
		}
	}
	return n
}

func TestConcurrentLastAdministrator(t *testing.T) {
	t.Parallel()
	type call = func() error
	// Each case makes two administrators, A and B, and two changes to
	// different objects that each would leave one of them.
	twoGroups := func(e *env) (a, b sqlusers.Account, g1, g2 sqlusers.Group) {
		a, b = e.user("alice"), e.user("bob")
		return a, b, e.group("one", adminRole, a), e.group("two", adminRole, b)
	}
	directAndGroup := func(e *env) (a, b sqlusers.Account, g sqlusers.Group) {
		a, b = e.user("alice", "admin"), e.user("bob")
		return a, b, e.group("admins", adminRole, b)
	}
	cases := map[string]func(*env, context.Context) (call, call){
		"remove from one group while removing from the other": func(e *env, ctx context.Context) (call, call) {
			a, b, g1, g2 := twoGroups(e)
			return func() error {
					_, err := e.svc.ChangeMembers(ctx, g1.ID, sqlusers.MemberChange{Remove: []string{a.ID}}, g1.Version)
					return err
				}, func() error {
					_, err := e.svc.ChangeMembers(ctx, g2.ID, sqlusers.MemberChange{Remove: []string{b.ID}}, g2.Version)
					return err
				}
		},
		"remove the role from one group while deleting the other": func(e *env, ctx context.Context) (call, call) {
			_, _, g1, g2 := twoGroups(e)
			return func() error {
				_, err := e.svc.UpdateGroup(ctx, g1.ID, sqlusers.GroupChange{Roles: roles()}, g1.Version)
				return err
			}, func() error { return e.svc.DeleteGroup(ctx, g2.ID, g2.Version) }
		},
		"demote A while B leaves the group": func(e *env, ctx context.Context) (call, call) {
			a, b, _ := directAndGroup(e)
			a, b = e.current(ctx, a.ID), e.current(ctx, b.ID)
			return func() error {
					_, err := e.svc.Update(ctx, a.ID, sqlusers.Change{Roles: roles()}, a.Version)
					return err
				}, func() error {
					_, err := e.svc.Update(ctx, b.ID, sqlusers.Change{Groups: ids()}, b.Version)
					return err
				}
		},
		"disable A while the group is deleted": func(e *env, ctx context.Context) (call, call) {
			a, _, g := directAndGroup(e)
			return func() error {
				_, err := e.svc.Update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}, a.Version)
				return err
			}, func() error { return e.svc.DeleteGroup(ctx, g.ID, g.Version) }
		},
		"disable A while B is deleted": func(e *env, ctx context.Context) (call, call) {
			a, b, _ := directAndGroup(e)
			b = e.current(ctx, b.ID)
			return func() error {
				_, err := e.svc.Update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}, a.Version)
				return err
			}, func() error { return e.svc.Delete(ctx, b.ID, b.Version) }
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			one, two := setup(e, t.Context())
			oneRefused(t, together(one, two), sqlusers.ErrLastAdmin)
			if n := usableAdmins(e); n != 1 {
				t.Errorf("usable administrators = %d, want 1", n)
			}
		})
	}
}

func TestConcurrentSameGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b := e.user("alice"), e.user("bob")
	g := e.group("admins", adminRole, a, b)
	members := []string{a.ID, b.ID}
	call := func(i int) func() error {
		return func() error {
			_, err := e.svc.ChangeMembers(t.Context(), g.ID, sqlusers.MemberChange{Remove: members[i : i+1]}, g.Version)
			return err
		}
	}
	errs := together(call(0), call(1))
	oneRefused(t, errs, sqlusers.ErrVersion)
	loser := 0
	if errs[1] != nil {
		loser = 1
	}
	err := e.members(t.Context(), g.ID, sqlusers.MemberChange{Remove: members[loser : loser+1]})
	wantErr(t, err, sqlusers.ErrLastAdmin, apperr.CodeConflict)
}

func TestConcurrentCallers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b := e.user("alice"), e.user("bob")
	g1, g2 := e.group("one", adminRole, a), e.group("two", adminRole, b)
	errs := together(func() error {
		_, err := e.svc.ChangeMembers(as(t.Context(), a.ID), g2.ID, sqlusers.MemberChange{Remove: []string{b.ID}}, g2.Version)
		return err
	}, func() error {
		_, err := e.svc.ChangeMembers(as(t.Context(), b.ID), g1.ID, sqlusers.MemberChange{Remove: []string{a.ID}}, g1.Version)
		return err
	})
	oneRefused(t, errs, sqlusers.ErrNotAdmin)
	if n := usableAdmins(e); n != 1 {
		t.Errorf("usable administrators = %d, want 1", n)
	}
}

func TestConcurrentCreateFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	call := func(name string) func() error {
		return func() error {
			_, err := e.svc.CreateFirst(t.Context(), sqlusers.NewAccount{Username: name, Password: "secret"})
			return err
		}
	}
	oneRefused(t, together(call("alice"), call("bob")), sqlusers.ErrUsersExist)
	if n := usableAdmins(e); n != 1 {
		t.Errorf("usable administrators = %d, want 1", n)
	}
}
