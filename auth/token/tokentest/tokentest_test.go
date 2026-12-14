package tokentest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/token/tokentest"
)

type scope struct {
	Roles []string
	Admin bool
}

func TestRunMemoryStore(t *testing.T) {
	t.Parallel()
	tokentest.Run(t, func(*testing.T) token.Store[scope] {
		return token.NewMemoryStore[scope]()
	}, func(i int) scope { return scope{Roles: []string{fmt.Sprint("r", i)}, Admin: i%2 == 0} })
}

func TestRunTxMemoryStore(t *testing.T) {
	t.Parallel()
	tokentest.RunTx(t, func(*testing.T) token.Store[scope] {
		return token.NewMemoryStore[scope]()
	}, nil, func(i int) scope { return scope{Roles: []string{fmt.Sprint("r", i)}} })
}

func TestFakeQuerier(t *testing.T) {
	t.Parallel()
	q := &tokentest.FakeQuerier{}
	res, err := q.ExecContext(t.Context(), "UPDATE x")
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		t.Errorf("ExecContext = %v, %v", n, err)
	}
	if rows, err := q.QueryContext(t.Context(), "SELECT 1"); err == nil {
		_ = rows.Close()
		t.Error("QueryContext succeeded, want an error")
	}
	if q.QueryRowContext(t.Context(), "SELECT 1") != nil {
		t.Error("QueryRowContext returned a row")
	}
	if got := q.Execs(); len(got) != 1 || got[0] != "UPDATE x" {
		t.Errorf("Execs = %v", got)
	}
}
