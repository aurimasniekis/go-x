package sqlusers_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// endAccessCalls are the calls that end all access on request.
var endAccessCalls = map[string]struct {
	enrolled bool
	reason   string
	action   sqlusers.Action
	call     func(ctx context.Context, e *env, a sqlusers.Account) error
}{
	"password": {reason: "password_changed", action: sqlusers.ActionAccountUpdated, call: func(ctx context.Context, e *env, a sqlusers.Account) error {
		return errOnly(e.svc.Update(ctx, a.ID, sqlusers.Change{Password: new("another"), EndAccess: true}, a.Version))
	}},
	// plainHasher returns the stored hash for the same password.
	"same hash": {reason: "password_changed", action: sqlusers.ActionAccountUpdated, call: func(ctx context.Context, e *env, a sqlusers.Account) error {
		return errOnly(e.svc.Update(ctx, a.ID, sqlusers.Change{Password: new("pw-carol"), EndAccess: true}, a.Version))
	}},
	"two-factor reset": {enrolled: true, reason: "two_factor_reset", action: sqlusers.ActionTwoFactorReset, call: resetEndingAccess},
	"nothing to reset": {reason: "two_factor_reset", action: sqlusers.ActionAccessEnded, call: resetEndingAccess},
}

func resetEndingAccess(ctx context.Context, e *env, a sqlusers.Account) error {
	return errOnly(e.svc.ResetTwoFactor(ctx, a.ID, sqlusers.WithEndAccess()))
}

func endAccessTarget(e *env, enrolled bool) sqlusers.Account {
	e.tb.Helper()
	if enrolled {
		return e.enrolled()
	}
	return e.user("carol", "viewer")
}

func TestEndAccess(t *testing.T) {
	t.Parallel()
	for name, tc := range endAccessCalls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, r := newRecordEnv(t)
			ctx := t.Context()
			a := endAccessTarget(e, tc.enrolled)
			other := e.user("erin")
			alive, otherAlive := e.signIn(a.ID), e.signIn(other.ID)
			r.reset(false)

			must(t, tc.call(ctx, e, a))

			if s, tok := alive(); s || tok {
				t.Errorf("session %v, token %v; want both ended", s, tok)
			}
			if s, tok := otherAlive(); !s || !tok {
				t.Errorf("another account: session %v, token %v", s, tok)
			}
			if want := []string{a.ID + " " + tc.reason}; !slices.Equal(e.revoked, want) {
				t.Errorf("WithRevoke calls = %v, want %v", e.revoked, want)
			}
			if len(r.got) != 1 || r.got[0].Action != tc.action || !r.got[0].AccessEnded || r.got[0].Account.ID != a.ID {
				t.Fatalf("recorded %+v", r.got)
			}
			got := e.get(a.ID)
			if got.TwoFactor {
				t.Error("two-factor stayed on")
			}
			// Ending access alone does not alter the account.
			if unchanged := tc.action == sqlusers.ActionAccessEnded; unchanged != (got.Version == a.Version) {
				t.Errorf("version %d, was %d", got.Version, a.Version)
			}
		})
	}
}

func TestEndAccessRollsBack(t *testing.T) {
	t.Parallel()
	failures := map[string]func(*env, *recorder){
		"sessions": func(e *env, _ *recorder) { e.failSessions.Store(true) },
		"tokens":   func(e *env, _ *recorder) { e.failTokens.Store(true) },
		"revoke":   func(e *env, _ *recorder) { e.failRevoke.Store(true) },
		"record":   func(_ *env, r *recorder) { r.reset(true) },
	}
	for who, fail := range failures {
		for name, tc := range endAccessCalls {
			t.Run(who+"/"+name, func(t *testing.T) {
				t.Parallel()
				e, r := newRecordEnv(t)
				a := endAccessTarget(e, tc.enrolled)
				alive := e.signIn(a.ID)
				fail(e, r)
				before, logged := e.dump(), e.logged()

				if err := tc.call(t.Context(), e, a); !errors.Is(err, errBoom) {
					t.Fatalf("error = %v", err)
				}

				if e.dump() != before || e.logged() != logged {
					t.Error("database changed")
				}
				if s, tok := alive(); !s || !tok {
					t.Errorf("session %v, token %v; want both alive", s, tok)
				}
			})
		}
	}
}

func TestEndAccessNeedsPassword(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change sqlusers.Change
	}{
		"alone":   {sqlusers.Change{EndAccess: true}},
		"profile": {sqlusers.Change{DisplayName: new("Carol"), EndAccess: true}},
		"roles":   {sqlusers.Change{Roles: roles("editor"), EndAccess: true}},
		"disable": {sqlusers.Change{Disabled: new(true), EndAccess: true}},
		"empty":   {sqlusers.Change{Password: new(""), EndAccess: true}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, r := newRecordEnv(t)
			a := e.user("carol", "viewer")
			alive := e.signIn(a.ID)
			r.reset(false)
			before := e.dump()

			_, err := e.svc.Update(t.Context(), a.ID, tc.change, a.Version)

			wantErr(t, err, sqlusers.ErrPasswordRequired, apperr.CodeInvalid)
			if e.dump() != before || len(r.got) != 0 || len(e.revoked) != 0 {
				t.Errorf("something happened: recorded %+v, revoked %v", r.got, e.revoked)
			}
			if s, tok := alive(); !s || !tok {
				t.Errorf("session %v, token %v; want both alive", s, tok)
			}
		})
	}
}

// The flag is not a profile edit: the caller must be an administrator.
func TestEndAccessNeedsAdmin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.user("carol", "viewer")
	ctx := as(t.Context(), a.ID)

	_, err := e.svc.Update(ctx, a.ID, sqlusers.Change{DisplayName: new("Carol"), EndAccess: true}, a.Version)
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	_, err = e.svc.ResetTwoFactor(ctx, a.ID, sqlusers.WithEndAccess())
	wantErr(t, err, sqlusers.ErrNotAdmin, apperr.CodeForbidden)
	if len(e.revoked) != 0 {
		t.Errorf("WithRevoke ran: %v", e.revoked)
	}
}

// Without the option the records say that not all access ended. A nil option is
// ignored.
func TestRecordWithoutEndAccess(t *testing.T) {
	t.Parallel()
	e, r := newRecordEnv(t)
	ctx := t.Context()
	a := e.user("carol")
	r.reset(false)

	must(t, errOnly(e.svc.ResetTwoFactor(ctx, a.ID, nil)))
	if len(r.got) != 1 || r.got[0].Action != sqlusers.ActionSessionsEnded || r.got[0].AccessEnded {
		t.Errorf("reset: recorded %+v", r.got)
	}
	r.reset(false)
	must(t, e.update(ctx, a.ID, sqlusers.Change{Password: new("another")}))
	if len(r.got) != 1 || r.got[0].AccessEnded {
		t.Errorf("password: recorded %+v", r.got)
	}
	r.reset(false)
	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	if len(r.got) != 1 || !r.got[0].AccessEnded {
		t.Errorf("disable: recorded %+v", r.got)
	}
}

func TestEndAccessWithoutTokensAndRevoke(t *testing.T) {
	t.Parallel()
	var got []sqlusers.Recorded
	record := func(_ context.Context, _ *sqlitedb.Tx, c sqlusers.Recorded) error {
		got = append(got, c)
		return nil
	}
	e := newEnvOn(t, newDB(t), policy(), append(storeOptions(), sqlusers.WithRecord(record))...)
	svc, err := sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions),
		sqlusers.WithRBAC(e.engine), sqlusers.WithHasher(plainHasher{}))
	must(t, err)
	ctx := t.Context()
	a := e.user("carol")

	alive := e.signIn(a.ID)
	_, err = svc.Update(ctx, a.ID, sqlusers.Change{Password: new("another"), EndAccess: true}, a.Version)
	must(t, err)
	if s, tok := alive(); s || !tok {
		t.Errorf("password: session %v, token %v", s, tok)
	}
	alive = e.signIn(a.ID)
	must(t, errOnly(svc.ResetTwoFactor(ctx, a.ID, sqlusers.WithEndAccess())))
	if s, tok := alive(); s || !tok {
		t.Errorf("reset: session %v, token %v", s, tok)
	}
	if len(got) != 3 || !got[1].AccessEnded || !got[2].AccessEnded {
		t.Errorf("recorded %+v", got)
	}
}
