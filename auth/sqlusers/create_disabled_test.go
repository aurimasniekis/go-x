package sqlusers_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

func TestCreateDisabled(t *testing.T) {
	t.Parallel()
	e, r := newRecordEnv(t)
	ctx := t.Context()
	g := e.group("team", []rbac.Role{"editor"})
	r.reset(false)

	a, err := e.svc.Create(ctx, sqlusers.NewAccount{
		Username: "bob", Password: "pw-bob", Roles: []rbac.Role{"viewer"}, Groups: []string{g.ID}, Disabled: true,
	})
	must(t, err)

	if !a.Disabled || !a.HasPassword || !slices.Equal(a.EffectiveRoles, []rbac.Role{"editor", "viewer"}) {
		t.Errorf("created %+v", a)
	}
	if len(r.got) != 1 || r.got[0].Action != sqlusers.ActionAccountCreated || !r.got[0].Account.Disabled ||
		r.got[0].AccessEnded || r.got[0].RevokedTokens != 0 {
		t.Errorf("recorded %+v", r.got)
	}
	if len(e.revoked) != 0 {
		t.Errorf("WithRevoke ran: %v", e.revoked)
	}
	_, err = e.store.UserByUsername(ctx, "bob")
	if !errors.Is(err, webapi.ErrNotFound) {
		t.Errorf("UserByUsername: %v", err)
	}
	_, err = e.store.UserByID(ctx, a.ID)
	if !errors.Is(err, webapi.ErrNotFound) {
		t.Errorf("UserByID: %v", err)
	}
	grants, err := e.store.LoadGrants(ctx)
	must(t, err)
	if len(grants) != 0 || e.engine.HoldsRole([]string{a.ID}, domain, "viewer") {
		t.Errorf("grants of a disabled account: %v", grants)
	}

	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(false)}))
	if _, err := e.store.UserByUsername(ctx, "bob"); err != nil {
		t.Errorf("after enabling: %v", err)
	}
	if !e.engine.HoldsRole([]string{a.ID}, domain, "viewer") || !e.engine.HoldsRole([]string{a.ID}, domain, "editor") {
		t.Error("roles not granted after enabling")
	}
}

func TestCreateFirstDisabled(t *testing.T) {
	t.Parallel()
	e, r := newRecordEnv(t)
	h := &countingHasher{}
	svc, err := sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions),
		sqlusers.WithRBAC(e.engine), sqlusers.WithHasher(h))
	must(t, err)
	before := e.dump()

	_, err = svc.CreateFirst(t.Context(), sqlusers.NewAccount{Username: "alice", Password: "pw-alice", Disabled: true})

	wantErr(t, err, sqlusers.ErrInvalidOption, apperr.CodeInvalid)
	if e.dump() != before || len(r.got) != 0 || e.logged() != 0 {
		t.Errorf("something was stored: recorded %+v", r.got)
	}
	if h.n.Load() != 0 {
		t.Error("the password was hashed")
	}
}

// A disabled account is held to the rules of an enabled one.
func TestManagersCreateDisabled(t *testing.T) {
	t.Parallel()
	m := newManaged(t)
	ctx := t.Context()
	// Read before the dump: the refusal must not store anything.
	before := m.dump()

	_, err := m.svc.Create(as(ctx, m.manager.ID), sqlusers.NewAccount{Username: "eve", Roles: []rbac.Role{"admin"}, Disabled: true})
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	if m.dump() != before {
		t.Error("something was stored")
	}
	a, err := m.svc.Create(as(ctx, m.manager.ID), sqlusers.NewAccount{Username: "bob", Roles: []rbac.Role{"viewer"}, Disabled: true})
	must(t, err)
	if !a.Disabled {
		t.Error("not disabled")
	}
	// A disabled account is no caller.
	_, err = m.svc.Create(as(ctx, a.ID), sqlusers.NewAccount{Username: "carol", Disabled: true})
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
}

func TestGetTxMissingAndCanceled(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.GetTx(t.Context(), e.db.Read(), "usr_missing")
	wantErr(t, err, sqlusers.ErrNotFound, apperr.CodeNotFound)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.svc.GetTx(ctx, e.db.Read(), "usr_missing"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled context: %v", err)
	}
}
