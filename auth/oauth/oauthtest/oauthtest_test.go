package oauthtest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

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

// A GrantStore without TxStore refuses its Tx methods.
func TestGrantStoreWithoutTx(t *testing.T) {
	t.Parallel()
	oauthtest.Run(t, func(*testing.T) oauth.Store[payload] {
		return grantsOnly{oauth.NewMemoryStore[payload]()}
	}, func(i int) payload { return payload{Project: fmt.Sprint("p", i)} })
}

// grantsOnly is a MemoryStore as a GrantStore that has no transactions.
type grantsOnly struct{ *memory }

type memory = oauth.MemoryStore[payload]

func (grantsOnly) RevokeGrantsTx(context.Context, oauth.Querier, oauth.GrantSelector, string, time.Time) ([]oauth.GrantRef, error) {
	return nil, oauth.ErrTxUnsupported
}

func (grantsOnly) TouchGrantTx(context.Context, oauth.Querier, string, time.Time) error {
	return oauth.ErrTxUnsupported
}

func (grantsOnly) InsertClientTx(context.Context, oauth.Querier, oauth.Client) error {
	return oauth.ErrTxUnsupported
}

func (grantsOnly) UpdateClientTx(context.Context, oauth.Querier, oauth.Client) error {
	return oauth.ErrTxUnsupported
}

func (grantsOnly) DeleteClientTx(context.Context, oauth.Querier, string) error {
	return oauth.ErrTxUnsupported
}

func (grantsOnly) RotateRefreshTx(context.Context, oauth.Querier, string, time.Time, time.Time) (bool, error) {
	return false, oauth.ErrTxUnsupported
}

func (grantsOnly) ClaimRepeatTx(context.Context, oauth.Querier, string, time.Time, time.Time, int) (bool, error) {
	return false, oauth.ErrTxUnsupported
}

func (grantsOnly) AdoptReplacementTx(context.Context, oauth.Querier, string, string, time.Time) (bool, error) {
	return false, oauth.ErrTxUnsupported
}

// PutClientTx hides the TxStore method, so that grantsOnly is not a TxStore.
func (grantsOnly) PutClientTx() {}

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
