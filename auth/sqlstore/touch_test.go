package sqlstore_test

import (
	"net/netip"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// With another connection holding the write lock, a last-use write is tried
// once, while other writes are still retried.
func TestTouchIsNotRetried(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		retries int
	)
	db := sqlitetest.Open(t,
		sqlitetest.Exempt("sqlstore.install", "sqlstore.install_oauth"),
		sqlitetest.With(sqlitedb.WithBusyTimeout(0)),
		sqlitetest.BusyRetry(func(string, int, error) {
			mu.Lock()
			defer mu.Unlock()
			retries++
		}))
	ctx := t.Context()
	if err := sqlstore.Install(ctx, db); err != nil {
		t.Fatal(err)
	}

	if err := sqlstore.InstallOAuth(ctx, db); err != nil {
		t.Fatal(err)
	}

	other, err := sqlitedb.Open(ctx, db.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	holder, err := other.Write().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() }) // runs before other.Close
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}

	sessions := sqlstore.Sessions(db)
	tokens := sqlstore.Tokens[struct{}](db)
	grants := sqlstore.OAuth[struct{}](db)
	at := fixedClock()()
	tests := []struct {
		name        string
		write       func() error
		wantRetries int
	}{
		{"session touch", func() error { return sessions.Touch(ctx, []byte("d"), at) }, 0},
		{"token touch", func() error { return tokens.Touch(ctx, "tok_1", at, netip.Addr{}, at) }, 0},
		{"oauth touch grant", func() error { return grants.TouchGrant(ctx, "g", at) }, 0},
		{"oauth mark client used", func() error { return grants.MarkClientUsed(ctx, "c", at) }, 0},
		{
			"ordinary write",
			func() error { return sessions.Revoke(ctx, []byte("d"), session.ReasonLogout, at) },
			sqlitedb.DefaultMaxAttempts - 1,
		},
	}
	for _, tt := range tests { // in order: they share the retry counter
		mu.Lock()
		retries = 0
		mu.Unlock()
		err := tt.write()
		if !sqlitedb.IsBusy(err) {
			t.Errorf("%s: error = %v, want busy", tt.name, err)
		}
		mu.Lock()
		got := retries
		mu.Unlock()
		if got != tt.wantRetries {
			t.Errorf("%s: retries = %d, want %d", tt.name, got, tt.wantRetries)
		}
	}
}
