package tokentest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// FakeQuerier is a [token.Querier] that records the statements run through
// it and never touches a database. It lets a conformance suite check that
// the transactional path is used without importing an SQL driver. Exec
// reports one affected row; queries return an error. The memory store
// ignores its querier, so a FakeQuerier is enough for it. It is safe for
// concurrent use.
type FakeQuerier struct {
	mu    sync.Mutex
	execs []string
}

// ExecContext records query and reports one affected row.
func (f *FakeQuerier) ExecContext(_ context.Context, query string, _ ...any) (sql.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, query)
	return driver.RowsAffected(1), nil
}

// QueryContext always returns an error: the fake holds no rows.
func (f *FakeQuerier) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, errNoRows
}

// QueryRowContext returns nil: the fake holds no rows, so callers must
// not Scan it.
func (f *FakeQuerier) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

// Execs returns the statements run through ExecContext, in order.
func (f *FakeQuerier) Execs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.execs)
}

var errNoRows = errors.New("tokentest: FakeQuerier has no rows")

var _ token.Querier = (*FakeQuerier)(nil)

// RunTx checks the transactional path of the store returned by newStore,
// in subtests: the [token.TxStore] methods (skipped when the store does
// not implement it), and the manager's IssueTx, IssuePurposeTx,
// FindPurposeTx and RevokeTx on top of it, plus that a store without
// [token.TxStore] gets [token.ErrTxUnsupported]. newQuerier returns the
// querier to pass; nil means a [FakeQuerier]. An SQL store passes its
// transaction here and proves rollback in its own tests. newStore and
// scope are as in [Run]. Records are issued with a fixed clock, so no
// wall time is read.
func RunTx[S any](t *testing.T, newStore func(t *testing.T) token.Store[S], newQuerier func(t *testing.T) token.Querier, scope func(i int) S) {
	t.Helper()
	if newQuerier == nil {
		newQuerier = func(*testing.T) token.Querier { return &FakeQuerier{} }
	}
	s := suite[S]{newStore: newStore, scope: scope}
	checks := []struct {
		name string
		fn   func(t *testing.T, q token.Querier)
	}{
		{"StoreTx", s.storeTx},
		{"ManagerIssueRevokeTx", s.managerTx},
		{"ManagerPurposeTx", s.managerPurposeTx},
		{"Unsupported", s.unsupported},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) { c.fn(t, newQuerier(t)) })
	}
}

func (s suite[S]) storeTx(t *testing.T, q token.Querier) {
	t.Helper()
	ts, ok := s.newStore(t).(token.TxStore[S])
	if !ok {
		t.Skip("store does not implement token.TxStore")
	}
	ctx := t.Context()
	parent, child := s.record(1, "o", ""), s.record(2, "o", "rec001")
	secretless := s.record(3, "o", "")
	secretless.Purpose, secretless.Hint = "verify", ""
	for i, r := range []token.Record[S]{parent, child} {
		if err := ts.InsertTx(ctx, q, r, digest(i+1)); err != nil {
			t.Fatalf("InsertTx(%s): %v", r.ID, err)
		}
	}
	if err := ts.InsertTx(ctx, q, secretless, nil); err != nil {
		t.Fatalf("InsertTx without digest: %v", err)
	}
	if err := ts.InsertTx(ctx, q, parent, digest(9)); !errors.Is(err, token.ErrDuplicate) {
		t.Errorf("InsertTx with a stored ID = %v, want ErrDuplicate", err)
	}
	got, err := ts.GetTx(ctx, q, child.ID)
	if err != nil {
		t.Fatalf("GetTx: %v", err)
	}
	equal(t, "GetTx", got, child)
	if _, err := ts.GetTx(ctx, q, "nope"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("GetTx(unknown) = %v, want ErrNotFound", err)
	}
	list, err := ts.ListTx(ctx, q, token.Filter{Purpose: "verify"})
	if err != nil || len(list) != 1 || list[0].ID != secretless.ID {
		t.Errorf("ListTx(purpose) = %v, %v", list, err)
	}
	at := base.Add(time.Hour)
	if err := ts.RevokeTx(ctx, q, parent.ID, at); err != nil {
		t.Fatalf("RevokeTx: %v", err)
	}
	for _, id := range []string{parent.ID, child.ID} {
		if r, err := ts.GetTx(ctx, q, id); err != nil || !r.RevokedAt.Equal(at) {
			t.Errorf("after RevokeTx, %s: RevokedAt = %v, %v; want %v", id, r.RevokedAt, err, at)
		}
	}
	if err := ts.RevokeTx(ctx, q, "nope", at); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("RevokeTx(unknown) = %v, want ErrNotFound", err)
	}
}

// manager returns a manager over st with a fixed clock and deterministic IDs.
func (s suite[S]) manager(t *testing.T, st token.Store[S]) *token.Manager[S] {
	t.Helper()
	var n int
	m, err := token.NewManager(token.MustFormat("tt", "at"), st,
		token.WithClock(func() time.Time { return base }),
		token.WithIDFunc(func() string { n++; return fmt.Sprintf("id%03d", n) }))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

func (s suite[S]) managerTx(t *testing.T, q token.Querier) {
	t.Helper()
	st := s.newStore(t)
	if _, ok := st.(token.TxStore[S]); !ok {
		t.Skip("store does not implement token.TxStore")
	}
	ctx, m := t.Context(), s.manager(t, st)
	raw, parent, err := m.IssueTx(ctx, q, token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1), Purpose: "api"})
	if err != nil || raw == "" || parent.Purpose != "api" {
		t.Fatalf("IssueTx = %q, %+v, %v", raw, parent, err)
	}
	if _, err := m.Authenticate(ctx, raw, parent.LastUsedIP); err != nil {
		t.Errorf("Authenticate(IssueTx token) = %v", err)
	}
	_, child, err := m.IssueTx(ctx, q, token.IssueInput[S]{ParentID: parent.ID, Scope: s.scope(1)})
	if err != nil || child.OwnerID != "o" {
		t.Fatalf("IssueTx(child) = %+v, %v", child, err)
	}
	if _, _, err := m.IssueTx(ctx, q, token.IssueInput[S]{ParentID: "nope", Scope: s.scope(1)}); !errors.Is(err, token.ErrInvalidParent) {
		t.Errorf("IssueTx(unknown parent) = %v, want ErrInvalidParent", err)
	}
	if err := m.RevokeTx(ctx, q, parent.ID); err != nil {
		t.Fatalf("RevokeTx: %v", err)
	}
	for _, id := range []string{parent.ID, child.ID} {
		if r, err := m.Get(ctx, id); err != nil || !r.Revoked() {
			t.Errorf("after RevokeTx, %s revoked = %v, %v", id, r.Revoked(), err)
		}
	}
	if err := m.RevokeTx(ctx, q, "nope"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("RevokeTx(unknown) = %v, want ErrNotFound", err)
	}
}

func (s suite[S]) managerPurposeTx(t *testing.T, q token.Querier) {
	t.Helper()
	st := s.newStore(t)
	if _, ok := st.(token.TxStore[S]); !ok {
		t.Skip("store does not implement token.TxStore")
	}
	ctx, m := t.Context(), s.manager(t, st)
	rec, err := m.IssuePurposeTx(ctx, q, token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1), Purpose: "verify", TTL: time.Hour})
	if err != nil || rec.Hint != "" || rec.Purpose != "verify" {
		t.Fatalf("IssuePurposeTx = %+v, %v", rec, err)
	}
	got, err := m.FindPurposeTx(ctx, q, "o", "verify")
	if err != nil || got.ID != rec.ID {
		t.Fatalf("FindPurposeTx = %+v, %v; want %s", got, err, rec.ID)
	}
	if _, err := m.FindPurposeTx(ctx, q, "other", "verify"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurposeTx(other owner) = %v, want ErrNotFound", err)
	}
	if _, err := m.IssuePurposeTx(ctx, q, token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1)}); !errors.Is(err, token.ErrInvalidPurpose) {
		t.Errorf("IssuePurposeTx without purpose = %v, want ErrInvalidPurpose", err)
	}
	if err := m.RevokeTx(ctx, q, rec.ID); err != nil {
		t.Fatalf("RevokeTx: %v", err)
	}
	if _, err := m.FindPurposeTx(ctx, q, "o", "verify"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurposeTx after revoke = %v, want ErrNotFound", err)
	}
}

// plainStore hides the TxStore methods of a store.
type plainStore[S any] struct{ token.Store[S] }

func (s suite[S]) unsupported(t *testing.T, q token.Querier) {
	t.Helper()
	ctx, m := t.Context(), s.manager(t, plainStore[S]{s.newStore(t)})
	in := token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1), Purpose: "p"}
	_, _, err1 := m.IssueTx(ctx, q, in)
	_, err2 := m.IssuePurposeTx(ctx, q, in)
	_, err3 := m.FindPurposeTx(ctx, q, "o", "p")
	err4 := m.RevokeTx(ctx, q, "x")
	for i, err := range []error{err1, err2, err3, err4} {
		if !errors.Is(err, token.ErrTxUnsupported) {
			t.Errorf("Tx method %d on a plain store = %v, want ErrTxUnsupported", i, err)
		}
	}
	if recs, err := m.List(ctx, token.Filter{}); err != nil || len(recs) != 0 {
		t.Errorf("a refused Tx call wrote records: %v, %v", recs, err)
	}
}
