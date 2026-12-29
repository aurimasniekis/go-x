package sqlstore_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// A read whose end is busy runs again after it has read its rows; the result
// must be that of one attempt.
func TestListAfterRetriedRead(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	db := sqlitetest.Open(t,
		sqlitetest.Exempt("sqlstore.install"),
		sqlitetest.CommitFault(func(name string) error {
			if name == "session.list" && attempts.Add(1) == 1 {
				return sqlitetest.Busy()
			}
			return nil
		}))
	ctx := t.Context()
	if err := sqlstore.Install(ctx, db); err != nil {
		t.Fatal(err)
	}
	st := sqlstore.Sessions(db)
	at := fixedClock()()
	for _, id := range []string{"s1", "s2"} {
		s := session.Session{ID: id, UserID: "u", CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour)}
		if err := st.Create(ctx, s, []byte(id), []byte("c")); err != nil {
			t.Fatal(err)
		}
	}

	list, err := st.List(ctx, "u")
	if err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
	if len(list) != 2 || list[0].ID != "s1" || list[1].ID != "s2" {
		t.Errorf("List = %+v, want s1 and s2 once each", list)
	}
}

// A write that fails to commit is rolled back, so it reports nothing done.
func TestNoResultFromRolledBackWrite(t *testing.T) {
	t.Parallel()

	var failing atomic.Bool
	errCommit := errors.New("commit failed")
	db := sqlitetest.Open(t,
		sqlitetest.Exempt("sqlstore.install"),
		sqlitetest.CommitFault(func(string) error {
			if failing.Load() {
				return errCommit
			}
			return nil
		}))
	ctx := t.Context()
	if err := sqlstore.Install(ctx, db); err != nil {
		t.Fatal(err)
	}
	st := sqlstore.Sessions(db)
	at := fixedClock()()
	s := session.Session{ID: "s1", UserID: "u", Scope: "sc", CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour)}
	if err := st.Create(ctx, s, []byte("d"), []byte("c")); err != nil {
		t.Fatal(err)
	}
	failing.Store(true)

	tests := []struct {
		name string
		call func() (any, error)
		want any
	}{
		{"revoke user", func() (any, error) { return st.RevokeUser(ctx, "u", "", "r", at) }, int64(0)},
		{"revoke scope", func() (any, error) { return st.RevokeScope(ctx, "sc", "r", at) }, int64(0)},
		// The session is expired at this cutoff, so a batch deletes it.
		{"purge", func() (any, error) { return st.Purge(ctx, at.Add(2*time.Hour), at) }, int64(0)},
		{
			"backoff update",
			func() (any, error) {
				return sqlstore.Backoff(db).Update(ctx, "k", ratelimit.BackoffUpdate{Now: at, Failures: 1})
			},
			ratelimit.BackoffState{},
		},
	}
	for _, tt := range tests { // every write fails, so they share the session
		got, err := tt.call()
		if !errors.Is(err, errCommit) {
			t.Errorf("%s: error = %v, want the commit error", tt.name, err)
		}
		if got != tt.want {
			t.Errorf("%s = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}
