package sessiontest_test

import (
	"context"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/session/sessiontest"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	sessiontest.Run(t, func(*testing.T) session.Store { return session.NewMemoryStore() })
}

// queryingStore stands in for a SQL store: its Tx methods use the
// Querier first, as a real store would, and then delegate.
type queryingStore struct{ *session.MemoryStore }

func (s queryingStore) CreateTx(ctx context.Context, q session.Querier, ss session.Session, d, c []byte) error {
	if _, err := q.ExecContext(ctx, "INSERT"); err != nil {
		return err
	}
	return s.MemoryStore.CreateTx(ctx, q, ss, d, c)
}

func (s queryingStore) ByDigestTx(ctx context.Context, q session.Querier, d []byte) (session.Session, []byte, error) {
	rows, err := q.QueryContext(ctx, "SELECT")
	if err != nil {
		return session.Session{}, nil, err
	}
	_ = rows.Close()
	return s.MemoryStore.ByDigestTx(ctx, q, d)
}

func (s queryingStore) RevokeTx(ctx context.Context, q session.Querier, d []byte, r string, at time.Time) error {
	if err := q.QueryRowContext(ctx, "UPDATE").Err(); err != nil {
		return err
	}
	return s.MemoryStore.RevokeTx(ctx, q, d, r, at)
}

func (s queryingStore) RevokeIDTx(ctx context.Context, q session.Querier, u, id, r string, at time.Time) error {
	if _, err := q.ExecContext(ctx, "UPDATE"); err != nil {
		return err
	}
	return s.MemoryStore.RevokeIDTx(ctx, q, u, id, r, at)
}

func (s queryingStore) RevokeUserTx(ctx context.Context, q session.Querier, u, e, r string, at time.Time) (int64, error) {
	if _, err := q.ExecContext(ctx, "UPDATE"); err != nil {
		return 0, err
	}
	return s.MemoryStore.RevokeUserTx(ctx, q, u, e, r, at)
}

// TestQueryingStore runs the suite over a store that writes through the
// Querier, which fails: the transactional checks must accept that.
func TestQueryingStore(t *testing.T) {
	t.Parallel()
	sessiontest.Run(t, func(*testing.T) session.Store { return queryingStore{session.NewMemoryStore()} })
}

func (s queryingStore) ReauthenticateTx(ctx context.Context, q session.Querier, d []byte, authAt, mfaAt time.Time) error {
	if _, err := q.ExecContext(ctx, "UPDATE"); err != nil {
		return err
	}
	return s.MemoryStore.ReauthenticateTx(ctx, q, d, authAt, mfaAt)
}

// plainStore hides every optional interface of the memory store.
type plainStore struct{ session.Store }

func TestPlainStore(t *testing.T) {
	t.Parallel()
	sessiontest.Run(t, func(*testing.T) session.Store { return plainStore{session.NewMemoryStore()} })
}
