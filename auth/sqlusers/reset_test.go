package sqlusers_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auth/sqlusers"
)

// A reset with no second factor to turn off ends the sessions and nothing
// else.
func TestResetTwoFactorEndsSessions(t *testing.T) {
	t.Parallel()
	e, r := newRecordEnv(t)
	ctx := t.Context()
	a := e.user("carol", "viewer")
	alive := e.signIn(a.ID)
	r.reset(false)

	got, err := e.svc.ResetTwoFactor(ctx, a.ID)
	must(t, err)

	if s, tok := alive(); s || !tok {
		t.Errorf("session %v, token %v; want only the session ended", s, tok)
	}
	if len(e.revoked) != 0 {
		t.Errorf("WithRevoke ran: %v", e.revoked)
	}
	if got.Version != a.Version || e.get(a.ID).Version != a.Version {
		t.Errorf("version %d, was %d", got.Version, a.Version)
	}
	if len(r.got) != 1 || r.got[0].Action != sqlusers.ActionSessionsEnded || r.got[0].AccessEnded || r.got[0].Account.ID != a.ID {
		t.Fatalf("recorded %+v", r.got)
	}

	// It is recorded also with no session left.
	r.reset(false)
	must(t, errOnly(e.svc.ResetTwoFactor(ctx, a.ID)))
	if len(r.got) != 1 {
		t.Errorf("recorded %+v", r.got)
	}
}

func TestResetTwoFactorWithNothingToResetRollsBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.user("carol")
	e.signIn(a.ID)
	before := e.dump()
	e.failSessions.Store(true)

	_, err := e.svc.ResetTwoFactor(t.Context(), a.ID)

	if !errors.Is(err, errBoom) || e.dump() != before {
		t.Errorf("error = %v, database changed = %t", err, e.dump() != before)
	}
}
