package main

import (
	"log/slog"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/auth/rbac"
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
	if err := migrate(ctx, db, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	st := userStore{db}
	alice, err := st.createUser(ctx, "alice", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.createUser(ctx, "bob", "hash"); err != nil {
		t.Fatal(err)
	}
	if err := st.beginTOTP(ctx, alice.ID, []byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if err := st.enableTOTP(ctx, alice.ID, 1, [][]byte{{1}, {2}, {3}}); err != nil {
		t.Fatal(err)
	}

	wantCodes, err := st.unusedRecovery(ctx, alice.ID)
	if err != nil || len(wantCodes) != 3 {
		t.Fatalf("unusedRecovery = %d codes, %v; want 3", len(wantCodes), err)
	}
	gotCodes := retried(t, &busy, func() ([]recoveryCode, error) {
		return st.unusedRecovery(ctx, alice.ID)
	})
	if !reflect.DeepEqual(gotCodes, wantCodes) {
		t.Errorf("unusedRecovery after a retry = %v, want %v", gotCodes, wantCodes)
	}

	wantUsers, err := st.listUsers(ctx)
	if err != nil || len(wantUsers) != 2 {
		t.Fatalf("listUsers = %d users, %v; want 2", len(wantUsers), err)
	}
	gotUsers := retried(t, &busy, func() ([]User, error) {
		return st.listUsers(ctx)
	})
	if !reflect.DeepEqual(gotUsers, wantUsers) {
		t.Errorf("listUsers after a retry = %v, want %v", gotUsers, wantUsers)
	}

	wantGrants, err := st.LoadGrants(ctx)
	if err != nil || len(wantGrants) != 2 {
		t.Fatalf("LoadGrants = %d grants, %v; want 2", len(wantGrants), err)
	}
	gotGrants := retried(t, &busy, func() ([]rbac.Grant, error) {
		return st.LoadGrants(ctx)
	})
	if !reflect.DeepEqual(gotGrants, wantGrants) {
		t.Errorf("LoadGrants after a retry = %v, want %v", gotGrants, wantGrants)
	}
}
