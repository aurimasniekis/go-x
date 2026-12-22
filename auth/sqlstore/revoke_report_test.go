package sqlstore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// errRollback makes a test transaction roll back.
var errRollback = errors.New("roll back")

// rolledBack runs fn in a transaction of db that is then rolled back.
func rolledBack(t *testing.T, db *sqlitedb.DB, fn func(tx *sqlitedb.Tx)) {
	t.Helper()
	err := db.Tx(t.Context(), "test.rollback", func(tx *sqlitedb.Tx) error {
		fn(tx)
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("Tx = %v, want the rollback", err)
	}
}

// report checks one result of a revoke report.
func report(t *testing.T, name string, got bool, err error, want bool) {
	t.Helper()
	if err != nil || got != want {
		t.Errorf("%s = %t, %v, want %t, nil", name, got, err, want)
	}
}

func TestManagerRevokeIDReport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	m, err := session.NewManager(sqlstore.Sessions(db))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	_, s, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	rolledBack(t, db, func(tx *sqlitedb.Tx) {
		got, err := m.RevokeIDReportTx(ctx, tx, "alice", s.ID, "test")
		report(t, "RevokeIDReportTx", got, err, true)
		got, err = m.RevokeIDReportTx(ctx, tx, "alice", s.ID, "test")
		report(t, "second RevokeIDReportTx", got, err, false)
		got, err = m.RevokeIDReportTx(ctx, tx, "bob", s.ID, "test")
		if got || !errors.Is(err, session.ErrNotFound) {
			t.Errorf("RevokeIDReportTx(other user) = %t, %v, want false, ErrNotFound", got, err)
		}
	})

	// The rollback left the session live, so this call ends it.
	got, err := m.RevokeIDReport(ctx, "alice", s.ID, "test")
	report(t, "RevokeIDReport", got, err, true)
	got, err = m.RevokeIDReport(ctx, "alice", s.ID, "test")
	report(t, "second RevokeIDReport", got, err, false)
	got, err = m.RevokeIDReport(ctx, "alice", "nope", "test")
	if got || !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeIDReport(unknown) = %t, %v, want false, ErrNotFound", got, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	got, err = m.RevokeIDReport(canceled, "alice", s.ID, "test")
	if got || !errors.Is(err, context.Canceled) {
		t.Errorf("RevokeIDReport(canceled) = %t, %v, want false, context.Canceled", got, err)
	}
}

func TestManagerRevokeReport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	format, err := token.NewFormat("app", "api")
	if err != nil {
		t.Fatalf("NewFormat: %v", err)
	}
	m, err := token.NewManager[scope](format, sqlstore.Tokens[scope](db))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	_, root, err := m.Issue(ctx, token.IssueInput[scope]{Name: "root", OwnerID: "alice"})
	if err != nil {
		t.Fatalf("Issue(root): %v", err)
	}
	_, child, err := m.Issue(ctx, token.IssueInput[scope]{Name: "child", ParentID: root.ID})
	if err != nil {
		t.Fatalf("Issue(child): %v", err)
	}

	rolledBack(t, db, func(tx *sqlitedb.Tx) {
		got, err := m.RevokeReportTx(ctx, tx, root.ID)
		report(t, "RevokeReportTx", got, err, true)
		got, err = m.RevokeReportTx(ctx, tx, root.ID)
		report(t, "second RevokeReportTx", got, err, false)
		got, err = m.RevokeReportTx(ctx, tx, "nope")
		if got || !errors.Is(err, token.ErrNotFound) {
			t.Errorf("RevokeReportTx(unknown) = %t, %v, want false, ErrNotFound", got, err)
		}
	})

	// The rollback left both live.
	got, err := m.RevokeReport(ctx, child.ID)
	report(t, "RevokeReport(child)", got, err, true)
	got, err = m.RevokeReport(ctx, root.ID)
	report(t, "RevokeReport(root) with a revoked child", got, err, true)
	got, err = m.RevokeReport(ctx, root.ID)
	report(t, "second RevokeReport(root)", got, err, false)
	got, err = m.RevokeReport(ctx, "nope")
	if got || !errors.Is(err, token.ErrNotFound) {
		t.Errorf("RevokeReport(unknown) = %t, %v, want false, ErrNotFound", got, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	got, err = m.RevokeReport(canceled, root.ID)
	if got || !errors.Is(err, context.Canceled) {
		t.Errorf("RevokeReport(canceled) = %t, %v, want false, context.Canceled", got, err)
	}
}
