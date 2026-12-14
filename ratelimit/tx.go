package ratelimit

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrTxUnsupported is returned by the Tx methods of [Backoff] and
// [BackoffAttempt] when the configured [BackoffStore] does not implement
// [TxStore]. They never fall back to a write outside the caller's
// transaction.
var ErrTxUnsupported = errors.New("ratelimit: store does not support transactions")

// Querier is the part of a database handle that a [TxStore] needs. It is
// satisfied by *sql.DB, *sql.Tx and *sql.Conn from database/sql, and by
// the transaction type of the sqlitedb module. Each module declares its own
// identical copy, so none depends on another for it.
//
// A store uses a Querier only for the duration of the call and never
// begins, commits or rolls back a transaction on it.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxStore is a [BackoffStore] that can also run in the caller's SQL
// transaction, so that throttling state commits or rolls back with the
// change that caused it (for example a failed login recorded in the same
// transaction as the audit event). Its methods mirror those of
// BackoffStore and take the [Querier] right after ctx; their contracts
// are the same. [MemoryStore] implements TxStore and ignores q, which may
// be nil for it.
type TxStore interface {
	BackoffStore
	// GetTx is [BackoffStore.Get] using q, so it sees q's uncommitted writes.
	GetTx(ctx context.Context, q Querier, key string) (BackoffState, bool, error)
	// UpdateTx is [BackoffStore.Update] using q.
	UpdateTx(ctx context.Context, q Querier, key string, u BackoffUpdate) (BackoffState, error)
	// ResetTx is [BackoffStore.Reset] using q.
	ResetTx(ctx context.Context, q Querier, key string) error
}

type (
	getFunc    func(ctx context.Context, key string) (BackoffState, bool, error)
	updateFunc func(ctx context.Context, key string, u BackoffUpdate) (BackoffState, error)
	resetFunc  func(ctx context.Context, key string) error
)

// bind returns the store's methods bound to q, or ErrTxUnsupported.
func (b *Backoff) bind(q Querier) (getFunc, updateFunc, resetFunc, error) {
	if b.store == nil {
		return nil, nil, nil, ErrNoStore
	}
	ts, ok := b.store.(TxStore)
	if !ok {
		return nil, nil, nil, ErrTxUnsupported
	}
	return func(ctx context.Context, key string) (BackoffState, bool, error) { return ts.GetTx(ctx, q, key) },
		func(ctx context.Context, key string, u BackoffUpdate) (BackoffState, error) {
			return ts.UpdateTx(ctx, q, key, u)
		},
		func(ctx context.Context, key string) error { return ts.ResetTx(ctx, q, key) },
		nil
}

// BlockedTx is [Backoff.Blocked] reading through q, so it sees the failures
// the caller's transaction has recorded but not committed. It returns
// [ErrNoStore] without a store and [ErrTxUnsupported] if the store does
// not implement [TxStore]; the result is then (true, 0, err), so a caller
// that ignores the error fails closed.
func (b *Backoff) BlockedTx(ctx context.Context, q Querier, keys ...string) (blocked bool, retryAfter time.Duration, err error) {
	get, _, _, err := b.bind(q)
	if err != nil {
		return true, 0, err
	}
	return b.blocked(ctx, get, keys)
}

// FailTx is [Backoff.Fail] writing through q, so the failure commits or
// rolls back with the caller's transaction. It returns [ErrNoStore] without
// a store and [ErrTxUnsupported] if the store does not implement
// [TxStore].
func (b *Backoff) FailTx(ctx context.Context, q Querier, keys ...string) error {
	_, update, _, err := b.bind(q)
	if err != nil {
		return err
	}
	return b.fail(ctx, update, keys)
}

// ResetTx is [Backoff.Reset] writing through q. It returns [ErrNoStore]
// without a store and [ErrTxUnsupported] if the store does not implement
// [TxStore].
func (b *Backoff) ResetTx(ctx context.Context, q Querier, keys ...string) error {
	_, _, reset, err := b.bind(q)
	if err != nil {
		return err
	}
	return b.reset(ctx, reset, keys)
}

// FailTx is [BackoffAttempt.Fail] writing through q. If the store does not
// implement [TxStore] it returns [ErrTxUnsupported] and leaves the attempt
// unresolved, so it can still be resolved with another method. Do not
// pass a context that the client's request can cancel, as for Fail.
func (a *BackoffAttempt) FailTx(ctx context.Context, q Querier) error {
	if a.b == nil {
		return nil
	}
	_, update, _, err := a.b.bind(q)
	if err != nil {
		return err
	}
	return a.fail(ctx, update)
}

// SucceedTx is [BackoffAttempt.Succeed] writing through q. If the store
// does not implement [TxStore] it returns [ErrTxUnsupported] and leaves the
// attempt unresolved.
func (a *BackoffAttempt) SucceedTx(ctx context.Context, q Querier, reset ...string) error {
	if a.b == nil {
		return nil
	}
	_, update, resetKey, err := a.b.bind(q)
	if err != nil {
		return err
	}
	return a.succeed(ctx, update, resetKey, reset)
}

// GetTx is [MemoryStore.Get]; q is ignored and may be nil.
func (s *MemoryStore) GetTx(ctx context.Context, _ Querier, key string) (BackoffState, bool, error) {
	return s.Get(ctx, key)
}

// UpdateTx is [MemoryStore.Update]; q is ignored and may be nil. A memory
// store cannot roll back.
func (s *MemoryStore) UpdateTx(ctx context.Context, _ Querier, key string, u BackoffUpdate) (BackoffState, error) {
	return s.Update(ctx, key, u)
}

// ResetTx is [MemoryStore.Reset]; q is ignored and may be nil.
func (s *MemoryStore) ResetTx(ctx context.Context, _ Querier, key string) error {
	return s.Reset(ctx, key)
}

var _ TxStore = (*MemoryStore)(nil)
