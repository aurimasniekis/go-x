package ratelimittest

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// ErrFakeQuerier is returned by every method of a [FakeQuerier].
var ErrFakeQuerier = errors.New("ratelimittest: fake querier used")

// FakeQuerier is a [ratelimit.Querier] that talks to no database: every
// method counts the call and returns [ErrFakeQuerier] (QueryRowContext
// returns nil). Pass it to [TestBackoffTxStore] to prove that a store that
// keeps its state in memory, like [ratelimit.MemoryStore], ignores the
// querier. A FakeQuerier is safe for concurrent use; the zero value is
// ready to use.
type FakeQuerier struct{ calls atomic.Int64 }

// Calls returns how many methods have been called on f.
func (f *FakeQuerier) Calls() int { return int(f.calls.Load()) }

// ExecContext counts the call and returns [ErrFakeQuerier].
func (f *FakeQuerier) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	f.calls.Add(1)
	return nil, ErrFakeQuerier
}

// QueryContext counts the call and returns [ErrFakeQuerier].
func (f *FakeQuerier) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	f.calls.Add(1)
	return nil, ErrFakeQuerier
}

// QueryRowContext counts the call and returns nil.
func (f *FakeQuerier) QueryRowContext(context.Context, string, ...any) *sql.Row {
	f.calls.Add(1)
	return nil
}

var _ ratelimit.Querier = (*FakeQuerier)(nil)

// TestBackoffTxStore runs the transactional contract of a
// [ratelimit.TxStore]: GetTx, UpdateTx and ResetTx behave like Get, Update
// and Reset (every rule of [ratelimit.BackoffUpdate.Apply]), what UpdateTx
// wrote is visible to GetTx and, after the transaction, to Get, and a
// [ratelimit.Backoff] on top of the store can fail, check, resolve and
// reset keys through FailTx, BlockedTx, [ratelimit.BackoffAttempt.FailTx],
// [ratelimit.BackoffAttempt.SucceedTx] and ResetTx. It also checks that
// Backoff's Tx methods return [ratelimit.ErrTxUnsupported] for a store
// that is not a TxStore.
//
// newStore returns an empty store. newQuerier returns the querier passed
// to the Tx methods: for a SQL store, a transaction on its test database
// (commit it in t.Cleanup, or return a *sql.DB); for an in-memory store,
// a [FakeQuerier] or nil. If newQuerier is nil, nil is passed.
//
// Subtests do not call t.Parallel.
func TestBackoffTxStore(t *testing.T, newStore func(t *testing.T) ratelimit.TxStore, newQuerier func(t *testing.T) ratelimit.Querier) {
	t.Helper()
	querier := func(t *testing.T) ratelimit.Querier {
		t.Helper()
		if newQuerier == nil {
			return nil
		}
		return newQuerier(t)
	}
	for _, tc := range []struct {
		name string
		run  func(t caseT, s ratelimit.TxStore, q ratelimit.Querier)
	}{
		{"tx update rules", testTxRules},
		{"tx reset", testTxReset},
		{"tx backoff", testTxBackoff},
		{"tx attempt", testTxAttempt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(caseT{t}, newStore(t), querier(t))
		})
	}
	t.Run("tx unsupported", testTxUnsupported)
}

// check fails the test with the formatted message unless cond holds.
func check(t caseT, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}

func testTxRules(t caseT, s ratelimit.TxStore, q ratelimit.Querier) {
	steps := []ratelimit.BackoffUpdate{
		upd(0, 1, 0), upd(time.Second, 0, 1), upd(2*time.Second, 1, -1),
		upd(3*time.Second, 0, -1), upd(-time.Second, 1, 1),
	}
	var want ratelimit.BackoffState
	found := false
	for i, u := range steps {
		want = u.Apply(want, found)
		found = true
		got, err := s.UpdateTx(t.Context(), q, "key", u)
		check(t, err == nil && same(got, want), "step %d: UpdateTx = %+v, %v; want %+v", i, got, err, want)
		gt, ok, err := s.GetTx(t.Context(), q, "key")
		check(t, err == nil && ok && same(gt, want), "step %d: GetTx = %+v, %v, %v; want %+v", i, gt, ok, err, want)
	}
	got, ok, err := s.GetTx(t.Context(), q, "missing")
	check(t, err == nil && !ok && got == (ratelimit.BackoffState{}), "GetTx(missing) = %+v, %v, %v; want zero state, false, nil", got, ok, err)
	got, ok, err = s.Get(t.Context(), "key")
	check(t, err == nil && ok && same(got, want), "Get after UpdateTx = %+v, %v, %v; want %+v", got, ok, err, want)
}

func testTxReset(t caseT, s ratelimit.TxStore, q ratelimit.Querier) {
	_, err := s.UpdateTx(t.Context(), q, "gone", upd(0, 2, 1))
	check(t, err == nil, "UpdateTx = %v", err)
	err = s.ResetTx(t.Context(), q, "gone")
	check(t, err == nil, "ResetTx = %v", err)
	err = s.ResetTx(t.Context(), q, "gone")
	check(t, err == nil, "second ResetTx = %v; want nil", err)
	got, ok, err := s.GetTx(t.Context(), q, "gone")
	check(t, err == nil && !ok, "GetTx after ResetTx = %+v, %v, %v; want not found", got, ok, err)
}

func testTxBackoff(t caseT, s ratelimit.TxStore, q ratelimit.Querier) {
	now := base()
	b := ratelimit.NewBackoff(s, ratelimit.WithClock(func() time.Time { return now }))
	ctx := t.Context()
	for range ratelimit.DefaultFree + 1 {
		err := b.FailTx(ctx, q, "account", "ip", "ip")
		check(t, err == nil, "FailTx = %v", err)
	}
	blocked, wait, err := b.BlockedTx(ctx, q, "account", "ip")
	check(t, err == nil && blocked && wait == ratelimit.DefaultBaseDelay,
		"BlockedTx = %v, %v, %v; want true, %v, nil", blocked, wait, err, ratelimit.DefaultBaseDelay)
	st, _, err := s.GetTx(ctx, q, "ip")
	check(t, err == nil && st.Failures == ratelimit.DefaultFree+1,
		"ip after FailTx = %+v, %v; want %d failures (a repeated key counts once)", st, err, ratelimit.DefaultFree+1)
	err = b.ResetTx(ctx, q, "account")
	check(t, err == nil, "ResetTx = %v", err)
	blocked, _, err = b.BlockedTx(ctx, q, "account")
	check(t, err == nil && !blocked, "BlockedTx after ResetTx = %v, %v; want false, nil", blocked, err)
}

func testTxAttempt(t caseT, s ratelimit.TxStore, q ratelimit.Querier) {
	now := base()
	b := ratelimit.NewBackoff(s, ratelimit.WithClock(func() time.Time { return now }))
	ctx := t.Context()

	fail, err := b.Attempt(ctx, "account", "ip")
	check(t, err == nil && fail.Allowed, "Attempt = %+v, %v; want allowed", fail, err)
	err = fail.FailTx(ctx, q)
	check(t, err == nil, "FailTx = %v", err)
	err = fail.FailTx(ctx, q)
	check(t, err == nil, "second FailTx = %v; want nil, it does nothing", err)
	st, _, err := s.GetTx(ctx, q, "ip")
	check(t, err == nil && st.Failures == 1 && st.Pending == 0, "ip after FailTx = %+v, %v; want 1 failure, none pending", st, err)

	ok, err := b.Attempt(ctx, "account", "ip")
	check(t, err == nil && ok.Allowed, "Attempt = %+v, %v; want allowed", ok, err)
	err = ok.SucceedTx(ctx, q, "account")
	check(t, err == nil, "SucceedTx = %v", err)
	_, found, err := s.GetTx(ctx, q, "account")
	check(t, err == nil && !found, "account after SucceedTx: found = %v, %v; want reset", found, err)
	st, _, err = s.GetTx(ctx, q, "ip")
	check(t, err == nil && st.Failures == 1 && st.Pending == 0, "ip after SucceedTx = %+v, %v; want 1 failure, none pending", st, err)
}

// plainStore hides the Tx methods of a store.
type plainStore struct{ ratelimit.BackoffStore }

func testTxUnsupported(t *testing.T) {
	ctx := t.Context()
	c := caseT{t}
	unsupported := func(what string, err error) {
		c.Helper()
		check(c, errors.Is(err, ratelimit.ErrTxUnsupported), "%s = %v; want ErrTxUnsupported", what, err)
	}
	b := ratelimit.NewBackoff(plainStore{ratelimit.NewMemoryStore()})
	unsupported("FailTx", b.FailTx(ctx, nil, "k"))
	unsupported("ResetTx", b.ResetTx(ctx, nil, "k"))
	blocked, _, err := b.BlockedTx(ctx, nil, "k")
	unsupported("BlockedTx", err)
	check(c, blocked, "BlockedTx blocked = false; want fail closed")
	a, err := b.Attempt(ctx, "k")
	check(c, err == nil && a.Allowed, "Attempt = %+v, %v", a, err)
	unsupported("attempt FailTx", a.FailTx(ctx, nil))
	unsupported("attempt SucceedTx", a.SucceedTx(ctx, nil))
	// The attempt is still unresolved, so it can be resolved plainly.
	err = a.Fail(ctx)
	check(c, err == nil, "Fail after unsupported = %v", err)
}
