package oauthtest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/oauth/oauthtest"
)

type payload struct{ Project string }

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	oauthtest.Run(t, func(*testing.T) oauth.Store[payload] {
		return oauth.NewMemoryStore[payload]()
	}, func(i int) payload { return payload{Project: fmt.Sprint("p", i)} })
}

// A store without the optional ClientSecretStore passes; those checks are
// skipped.
func TestStoreWithoutClientSecrets(t *testing.T) {
	t.Parallel()
	oauthtest.Run(t, func(*testing.T) oauth.Store[payload] {
		return struct{ oauth.Store[payload] }{oauth.NewMemoryStore[payload]()}
	}, func(i int) payload { return payload{Project: fmt.Sprint("p", i)} })
}

func TestRunTxMemoryStore(t *testing.T) {
	t.Parallel()
	oauthtest.RunTx(t, func(*testing.T) oauth.Store[payload] {
		return oauth.NewMemoryStore[payload]()
	}, nil, func(i int) payload { return payload{Project: fmt.Sprint("p", i)} })
}

// A store without TxStore passes; those checks are skipped.
func TestRunTxPlainStore(t *testing.T) {
	t.Parallel()
	oauthtest.RunTx(t, func(*testing.T) oauth.Store[payload] {
		return struct{ oauth.Store[payload] }{oauth.NewMemoryStore[payload]()}
	}, nil, func(i int) payload { return payload{Project: fmt.Sprint("p", i)} })
}

func TestFakeQuerier(t *testing.T) {
	t.Parallel()
	q := &oauthtest.FakeQuerier{}
	if _, err := q.ExecContext(t.Context(), "DELETE"); err != nil {
		t.Fatal(err)
	}
	rows, err := q.QueryContext(t.Context(), "SELECT")
	if err == nil {
		t.Fatal(rows.Err())
	}
	if q.QueryRowContext(t.Context(), "SELECT") != nil || len(q.Execs()) != 1 {
		t.Fatal("unexpected fake state")
	}
}
