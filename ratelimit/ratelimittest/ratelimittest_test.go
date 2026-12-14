package ratelimittest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/ratelimit/ratelimittest"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	ratelimittest.TestBackoffStore(t, func(*testing.T) ratelimit.BackoffStore {
		return ratelimit.NewMemoryStore()
	})
}

func TestMemoryTxStore(t *testing.T) {
	t.Parallel()
	q := &ratelimittest.FakeQuerier{}
	ratelimittest.TestBackoffTxStore(t,
		func(*testing.T) ratelimit.TxStore { return ratelimit.NewMemoryStore() },
		func(*testing.T) ratelimit.Querier { return q })
	if q.Calls() != 0 {
		t.Fatalf("MemoryStore used the querier %d times; want 0", q.Calls())
	}
}

func TestMemoryTxStoreNilQuerier(t *testing.T) {
	t.Parallel()
	ratelimittest.TestBackoffTxStore(t, func(*testing.T) ratelimit.TxStore { return ratelimit.NewMemoryStore() }, nil)
}

func TestFakeQuerier(t *testing.T) {
	t.Parallel()
	q := &ratelimittest.FakeQuerier{}
	ctx := t.Context()
	if _, err := q.ExecContext(ctx, "x"); err == nil {
		t.Error("ExecContext = nil error; want ErrFakeQuerier")
	}
	if rows, err := q.QueryContext(ctx, "x"); err == nil {
		_ = rows.Close()
		t.Error("QueryContext = nil error; want ErrFakeQuerier")
	}
	if q.QueryRowContext(ctx, "x") != nil {
		t.Error("QueryRowContext != nil")
	}
	if q.Calls() != 3 {
		t.Errorf("Calls = %d; want 3", q.Calls())
	}
}
