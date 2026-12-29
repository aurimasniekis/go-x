package sqlusers_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// issue gives the account n API tokens.
func (e *env) issue(id string, n int) {
	e.tb.Helper()
	for range n {
		_, _, err := e.tokens.Issue(e.tb.Context(), token.IssueInput[string]{Name: "t", OwnerID: id})
		must(e.tb, err)
	}
}

func TestRevokedTokens(t *testing.T) {
	t.Parallel()
	update := func(c sqlusers.Change) func(context.Context, *env, sqlusers.Account) error {
		return func(ctx context.Context, e *env, a sqlusers.Account) error {
			return errOnly(e.svc.Update(ctx, a.ID, c, a.Version))
		}
	}
	reset := func(opts ...sqlusers.ResetOption) func(context.Context, *env, sqlusers.Account) error {
		return func(ctx context.Context, e *env, a sqlusers.Account) error {
			return errOnly(e.svc.ResetTwoFactor(ctx, a.ID, opts...))
		}
	}
	cases := map[string]struct {
		disabled bool
		call     func(context.Context, *env, sqlusers.Account) error
		want     int64
	}{
		"disable": {call: update(sqlusers.Change{Disabled: new(true)}), want: 2},
		"enable":  {disabled: true, call: update(sqlusers.Change{Disabled: new(false)}), want: 2},
		"delete": {call: func(ctx context.Context, e *env, a sqlusers.Account) error {
			return e.svc.Delete(ctx, a.ID, a.Version)
		}, want: 2},
		"password with EndAccess": {call: update(sqlusers.Change{Password: new("another"), EndAccess: true}), want: 2},
		"reset with EndAccess":    {call: reset(sqlusers.WithEndAccess()), want: 2},
		"password":                {call: update(sqlusers.Change{Password: new("another")})},
		"reset":                   {call: reset()},
		"profile":                 {call: update(sqlusers.Change{DisplayName: new("Carol")})},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, r := newRecordEnv(t)
			a := e.user("carol", "viewer")
			if tc.disabled {
				must(t, e.update(t.Context(), a.ID, sqlusers.Change{Disabled: new(true)}))
				a = e.get(a.ID)
			}
			e.issue(a.ID, 2)
			e.issue(e.user("erin").ID, 1)
			r.reset(false)

			must(t, tc.call(t.Context(), e, a))

			if len(r.got) != 1 || r.got[0].RevokedTokens != tc.want {
				t.Fatalf("recorded %+v, want %d revoked", r.got, tc.want)
			}
			b, err := json.Marshal(r.got[0])
			must(t, err)
			if !strings.Contains(string(b), `"revoked_tokens":`) {
				t.Errorf("JSON %s", b)
			}
		})
	}
}

// Nothing is counted when there is no active token, or no WithTokens.
func TestRevokedTokensNone(t *testing.T) {
	t.Parallel()
	e, r := newRecordEnv(t)
	ctx := t.Context()
	a := e.user("carol")
	r.reset(false)

	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	e.issue(a.ID, 1)
	svc, err := sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine))
	must(t, err)
	must(t, errOnly(svc.Update(ctx, a.ID, sqlusers.Change{Disabled: new(false)}, e.get(a.ID).Version)))

	if len(r.got) != 2 || r.got[0].RevokedTokens != 0 || r.got[1].RevokedTokens != 0 || !r.got[1].AccessEnded {
		t.Errorf("recorded %+v", r.got)
	}
}

// A transaction that runs again reports the count of its last run only.
func TestRevokedTokensAfterARetry(t *testing.T) {
	t.Parallel()
	var armed, faulted atomic.Bool
	var between func()
	db := openDB(t,
		sqlitetest.CommitFault(func(name string) error {
			if name == "sqlusers.update" && armed.Load() && faulted.CompareAndSwap(false, true) {
				return sqlitetest.Busy()
			}
			return nil
		}),
		sqlitetest.BusyRetry(func(string, int, error) { between() }))
	must(t, sqlstore.Install(t.Context(), db))
	must(t, sqlusers.Install(t.Context(), db))
	var counts []int64
	record := func(_ context.Context, _ *sqlitedb.Tx, c sqlusers.Recorded) error {
		counts = append(counts, c.RevokedTokens)
		return nil
	}
	e := newEnvOn(t, db, policy(), append(storeOptions(), sqlusers.WithRecord(record))...)
	a := e.user("carol")
	e.issue(a.ID, 2)
	between = func() { e.issue(a.ID, 1) }
	counts = nil
	armed.Store(true)

	must(t, e.update(t.Context(), a.ID, sqlusers.Change{Disabled: new(true)}))

	// The first run, rolled back, revoked 2; the second also the new one.
	if !faulted.Load() || len(counts) != 2 || counts[0] != 2 || counts[1] != 3 {
		t.Errorf("counts = %v", counts)
	}
}
