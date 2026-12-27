package tokentest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/netip"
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
// not implement it), the [token.TxUpdater] method UpdateTx (skipped
// likewise), the [token.TxRevokeReporter] method RevokeReportTx (skipped
// likewise), and the manager's IssueTx, IssuePurposeTx, FindPurposeTx,
// RevokeTx, RevokeReportTx, RenameTx, SetExpiryTx and ValidateIDTx on top of them, plus that a store without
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
		{"ManagerRevokeReportTx", s.managerRevokeReportTx},
		{"ManagerPurposeTx", s.managerPurposeTx},
		{"UpdateStoreTx", s.updateStoreTx},
		{"ManagerUpdateTx", s.managerUpdateTx},
		{"Unsupported", s.unsupported},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) { c.fn(t, newQuerier(t)) })
	}
}

// must fails the test now unless err is nil.
func must(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// wantErr reports a test error unless err wraps want.
func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s = %v, want %v", what, err, want)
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
	must(t, "InsertTx parent", ts.InsertTx(ctx, q, parent, digest(1)))
	must(t, "InsertTx child", ts.InsertTx(ctx, q, child, digest(2)))
	must(t, "InsertTx without digest", ts.InsertTx(ctx, q, secretless, nil))
	wantErr(t, "InsertTx with a stored ID", ts.InsertTx(ctx, q, parent, digest(9)), token.ErrDuplicate)
	got, err := ts.GetTx(ctx, q, child.ID)
	must(t, "GetTx", err)
	equal(t, "GetTx", got, child)
	_, err = ts.GetTx(ctx, q, "nope")
	wantErr(t, "GetTx(unknown)", err, token.ErrNotFound)
	list, err := ts.ListTx(ctx, q, token.Filter{Purpose: "verify"})
	must(t, "ListTx", err)
	if len(list) != 1 || list[0].ID != secretless.ID {
		t.Errorf("ListTx(purpose) = %v", list)
	}
	at := base.Add(time.Hour)
	must(t, "RevokeTx", ts.RevokeTx(ctx, q, parent.ID, at))
	for _, id := range []string{parent.ID, child.ID} {
		r, err := ts.GetTx(ctx, q, id)
		must(t, "GetTx after RevokeTx", err)
		if !r.RevokedAt.Equal(at) {
			t.Errorf("after RevokeTx, %s: RevokedAt = %v, want %v", id, r.RevokedAt, at)
		}
	}
	wantErr(t, "RevokeTx(unknown)", ts.RevokeTx(ctx, q, "nope", at), token.ErrNotFound)
}

func (s suite[S]) managerRevokeReportTx(t *testing.T, q token.Querier) {
	t.Helper()
	st := s.newStore(t)
	_, tx := st.(token.TxStore[S])
	if _, rep := st.(token.TxRevokeReporter[S]); !tx || !rep {
		t.Skip("store does not implement token.TxStore and token.TxRevokeReporter")
	}
	ctx, m := t.Context(), s.manager(t, st)
	_, rec, err := m.IssueTx(ctx, q, token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1)})
	must(t, "IssueTx", err)
	for _, want := range []bool{true, false} {
		got, err := m.RevokeReportTx(ctx, q, rec.ID)
		must(t, "RevokeReportTx", err)
		if got != want {
			t.Errorf("RevokeReportTx = %t, want %t", got, want)
		}
	}
	_, err = m.RevokeReportTx(ctx, q, "nope")
	wantErr(t, "RevokeReportTx(unknown)", err, token.ErrNotFound)
}

func (s suite[S]) updateStoreTx(t *testing.T, q token.Querier) {
	t.Helper()
	st := s.newStore(t)
	tu, ok := st.(token.TxUpdater[S])
	if !ok {
		t.Skip("store does not implement token.TxUpdater")
	}
	ctx := t.Context()
	r := s.record(1, "o", "")
	must(t, "Insert", st.Insert(ctx, r, digest(1)))
	newExp := base.Add(48 * time.Hour)
	must(t, "UpdateTx", tu.UpdateTx(ctx, q, r.ID, func(p *token.Record[S]) error {
		p.Name, p.ExpiresAt = "renamed", newExp
		return nil
	}))
	got, err := st.Get(ctx, r.ID)
	must(t, "Get", err)
	want := r
	want.Name, want.ExpiresAt = "renamed", newExp
	equal(t, "UpdateTx", got, want)
	err = tu.UpdateTx(ctx, q, r.ID, func(*token.Record[S]) error { return errUpdate })
	wantErr(t, "UpdateTx with a failing fn", err, errUpdate)
	wantErr(t, "UpdateTx(unknown)", tu.UpdateTx(ctx, q, "nope", func(*token.Record[S]) error { return nil }), token.ErrNotFound)
}

func (s suite[S]) managerUpdateTx(t *testing.T, q token.Querier) {
	t.Helper()
	st := s.newStore(t)
	_, tx := st.(token.TxStore[S])
	if _, up := st.(token.TxUpdater[S]); !tx || !up {
		t.Skip("store does not implement token.TxStore and token.TxUpdater")
	}
	ctx, m := t.Context(), s.manager(t, st)
	_, rec, err := m.IssueTx(ctx, q, token.IssueInput[S]{Name: "old", OwnerID: "o", Scope: s.scope(1), TTL: time.Hour})
	must(t, "IssueTx", err)
	must(t, "RenameTx", m.RenameTx(ctx, q, rec.ID, "new"))
	exp := base.Add(2 * time.Hour)
	must(t, "SetExpiryTx", m.SetExpiryTx(ctx, q, rec.ID, exp))
	got, err := m.Get(ctx, rec.ID)
	must(t, "Get", err)
	if got.Name != "new" || !got.ExpiresAt.Equal(exp) {
		t.Errorf("after RenameTx and SetExpiryTx: name %q, expires %v", got.Name, got.ExpiresAt)
	}
	wantErr(t, "RenameTx(unknown)", m.RenameTx(ctx, q, "nope", "x"), token.ErrNotFound)
	wantErr(t, "SetExpiryTx(unknown)", m.SetExpiryTx(ctx, q, "nope", exp), token.ErrNotFound)
	must(t, "RevokeTx", m.RevokeTx(ctx, q, rec.ID))
	wantErr(t, "RenameTx(revoked)", m.RenameTx(ctx, q, rec.ID, "x"), token.ErrNotFound)
	wantErr(t, "SetExpiryTx(revoked)", m.SetExpiryTx(ctx, q, rec.ID, exp), token.ErrNotFound)
}

// manager returns a manager over st with a fixed clock and deterministic IDs.
func (s suite[S]) manager(t *testing.T, st token.Store[S]) *token.Manager[S] {
	t.Helper()
	var n int
	m, err := token.NewManager(token.MustFormat("tt", "at"), st,
		token.WithClock(func() time.Time { return base }),
		token.WithIDFunc(func() string { n++; return fmt.Sprintf("id%03d", n) }))
	must(t, "NewManager", err)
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
	must(t, "IssueTx", err)
	if raw == "" || parent.Purpose != "api" {
		t.Errorf("IssueTx = %q, %+v", raw, parent)
	}
	_, err = m.Authenticate(ctx, raw, netip.Addr{})
	must(t, "Authenticate(IssueTx token)", err)
	_, child, err := m.IssueTx(ctx, q, token.IssueInput[S]{ParentID: parent.ID, Scope: s.scope(1)})
	must(t, "IssueTx(child)", err)
	if child.OwnerID != "o" {
		t.Errorf("child owner = %q, want o", child.OwnerID)
	}
	_, _, err = m.IssueTx(ctx, q, token.IssueInput[S]{ParentID: "nope", Scope: s.scope(1)})
	wantErr(t, "IssueTx(unknown parent)", err, token.ErrInvalidParent)
	for _, id := range []string{parent.ID, child.ID} {
		r, err := m.ValidateIDTx(ctx, q, id)
		must(t, "ValidateIDTx", err)
		if r.ID != id {
			t.Errorf("ValidateIDTx(%s) = %s", id, r.ID)
		}
	}
	_, err = m.ValidateIDTx(ctx, q, "nope")
	wantErr(t, "ValidateIDTx(unknown)", err, token.ErrInvalid)
	must(t, "RevokeTx", m.RevokeTx(ctx, q, parent.ID))
	for _, id := range []string{parent.ID, child.ID} {
		r, err := m.Get(ctx, id)
		must(t, "Get after RevokeTx", err)
		if !r.Revoked() {
			t.Errorf("after RevokeTx, %s is not revoked", id)
		}
		_, err = m.ValidateIDTx(ctx, q, id)
		wantErr(t, "ValidateIDTx after RevokeTx", err, token.ErrInvalid)
	}
	wantErr(t, "RevokeTx(unknown)", m.RevokeTx(ctx, q, "nope"), token.ErrNotFound)
}

func (s suite[S]) managerPurposeTx(t *testing.T, q token.Querier) {
	t.Helper()
	st := s.newStore(t)
	if _, ok := st.(token.TxStore[S]); !ok {
		t.Skip("store does not implement token.TxStore")
	}
	ctx, m := t.Context(), s.manager(t, st)
	rec, err := m.IssuePurposeTx(ctx, q, token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1), Purpose: "verify", TTL: time.Hour})
	must(t, "IssuePurposeTx", err)
	if rec.Hint != "" || rec.Purpose != "verify" {
		t.Errorf("IssuePurposeTx = %+v", rec)
	}
	got, err := m.FindPurposeTx(ctx, q, "o", "verify")
	must(t, "FindPurposeTx", err)
	if got.ID != rec.ID {
		t.Errorf("FindPurposeTx = %s, want %s", got.ID, rec.ID)
	}
	_, err = m.FindPurposeTx(ctx, q, "other", "verify")
	wantErr(t, "FindPurposeTx(other owner)", err, token.ErrNotFound)
	_, err = m.IssuePurposeTx(ctx, q, token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1)})
	wantErr(t, "IssuePurposeTx without purpose", err, token.ErrInvalidPurpose)
	must(t, "RevokeTx", m.RevokeTx(ctx, q, rec.ID))
	_, err = m.FindPurposeTx(ctx, q, "o", "verify")
	wantErr(t, "FindPurposeTx after revoke", err, token.ErrNotFound)
}

// plainStore hides the TxStore methods of a store.
type plainStore[S any] struct{ token.Store[S] }

func (s suite[S]) unsupported(t *testing.T, q token.Querier) {
	t.Helper()
	ctx, m := t.Context(), s.manager(t, plainStore[S]{s.newStore(t)})
	in := token.IssueInput[S]{OwnerID: "o", Scope: s.scope(1), Purpose: "p"}
	_, _, err := m.IssueTx(ctx, q, in)
	wantErr(t, "IssueTx on a plain store", err, token.ErrTxUnsupported)
	_, err = m.IssuePurposeTx(ctx, q, in)
	wantErr(t, "IssuePurposeTx on a plain store", err, token.ErrTxUnsupported)
	_, err = m.FindPurposeTx(ctx, q, "o", "p")
	wantErr(t, "FindPurposeTx on a plain store", err, token.ErrTxUnsupported)
	wantErr(t, "RevokeTx on a plain store", m.RevokeTx(ctx, q, "x"), token.ErrTxUnsupported)
	_, err = m.RevokeReportTx(ctx, q, "x")
	wantErr(t, "RevokeReportTx on a plain store", err, token.ErrTxUnsupported)
	_, err = m.ValidateIDTx(ctx, q, "x")
	wantErr(t, "ValidateIDTx on a plain store", err, token.ErrTxUnsupported)
	wantErr(t, "RenameTx on a plain store", m.RenameTx(ctx, q, "x", "n"), token.ErrTxUnsupported)
	wantErr(t, "SetExpiryTx on a plain store", m.SetExpiryTx(ctx, q, "x", base.Add(time.Hour)), token.ErrTxUnsupported)
	recs, err := m.List(ctx, token.Filter{})
	must(t, "List", err)
	if len(recs) != 0 {
		t.Errorf("a refused Tx call wrote records: %v", recs)
	}
}
