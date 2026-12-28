package main

import (
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// retried runs read with one busy commit armed, so sqlitedb reruns the
// transaction's function, and fails the test if no retry happened.
func retried[T any](t *testing.T, busy *int, read func() (T, error)) T {
	t.Helper()
	*busy = 1
	got, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if *busy != 0 {
		t.Fatal("the busy commit did not trigger a retry")
	}
	return got
}

// TestReadsSafeToRerun checks that reads whose transaction is retried return
// the same rows as an undisturbed run, not rows from the failed attempt too.
func TestReadsSafeToRerun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	busy := 0
	db := sqlitetest.Open(t, sqlitetest.CommitFault(func(string) error {
		if busy > 0 {
			busy--
			return sqlitetest.Busy()
		}
		return nil
	}))
	st, err := newSQLUsers(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.create(ctx, "alice", "Alice", "hash", rbac.Role("member"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRecoveryCodes(ctx, id, [][]byte{{1}, {2}, {3}}); err != nil {
		t.Fatal(err)
	}

	wantCodes, err := st.UnusedRecoveryCodes(ctx, id)
	if err != nil || len(wantCodes) != 3 {
		t.Fatalf("UnusedRecoveryCodes = %d codes, %v; want 3", len(wantCodes), err)
	}
	gotCodes := retried(t, &busy, func() ([]webapi.RecoveryCode, error) {
		return st.UnusedRecoveryCodes(ctx, id)
	})
	if !reflect.DeepEqual(gotCodes, wantCodes) {
		t.Errorf("UnusedRecoveryCodes after a retry = %v, want %v", gotCodes, wantCodes)
	}

	wantGrants, err := st.LoadGrants(ctx)
	if err != nil || len(wantGrants) != 1 {
		t.Fatalf("LoadGrants = %d grants, %v; want 1", len(wantGrants), err)
	}
	gotGrants := retried(t, &busy, func() ([]rbac.Grant, error) {
		return st.LoadGrants(ctx)
	})
	if !reflect.DeepEqual(gotGrants, wantGrants) {
		t.Errorf("LoadGrants after a retry = %v, want %v", gotGrants, wantGrants)
	}
}
