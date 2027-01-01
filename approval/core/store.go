package approval

import (
	"context"
	"database/sql"
	"time"
)

// Querier is the part of *sql.DB, *sql.Tx, *sql.Conn and sqlitedb.Tx that this
// package uses. A method given one never begins or commits.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Hook runs as part of a store write, after the change and before it is kept.
// r is the request as stored. An error undoes the change and is returned. q is
// the transaction of the write, or nil for a store without one. A hook must
// not call the store.
type Hook func(ctx context.Context, q Querier, r Request) error

// Consumption asks a store to spend one use of a request.
type Consumption struct {
	ID     string
	Digest string
	Scope  string
	At     time.Time
	// Limit is how many uses may have been spent in all; ApprovedAfter is the
	// time the request must have been approved after.
	Limit         int
	ApprovedAfter time.Time
}

// Store keeps requests. Implementations must be safe for concurrent use, must
// make each write atomic (the hook included) and must not share memory with
// the caller: changing a returned Request changes nothing stored. Returned
// requests have the stored state; expiry is not applied.
type Store interface {
	// Insert stores r, unless a request with the same [Request.JoinKey] is
	// still open at r.CreatedAt: pending or approved with ExpiresAt later.
	// Then it returns that one and false, and does not run the hook. Otherwise,
	// when maxPending requests of r's tenant and requester are pending at
	// r.CreatedAt, it returns an error wrapping ErrTooManyPending.
	Insert(ctx context.Context, r Request, maxPending int, hook Hook) (Request, bool, error)
	// Get returns the request, or an error wrapping ErrNotFound.
	Get(ctx context.Context, id string) (Request, error)
	// List returns the requests that match f, whose State is meant at now and
	// whose Limit is set, ordered by CreatedAt then ID, starting after the
	// request f.After. An unknown After gives no results.
	List(ctx context.Context, f Filter, now time.Time) ([]Request, error)
	// Save replaces the requirement, state, step, uses left, expiry, approval
	// and closing times with those of r if the stored version is still
	// r.Version, adds the decision add if not nil, and raises the version by
	// one. Otherwise it returns an error wrapping ErrConflict. The operation,
	// its digest and the scope never change.
	Save(ctx context.Context, r Request, add *Decision, hook Hook) error
	// Consume spends one use if, in one atomic step, the request c.ID is
	// approved, has uses left, expires after c.At, has c.Digest and c.Scope,
	// was approved after c.ApprovedAfter and has spent fewer than c.Limit uses
	// (Requirement.Uses minus UsesLeft). The last use makes it Used, closed at c.At. It returns the new
	// request and true, or false without an error when the condition does not
	// hold.
	Consume(ctx context.Context, c Consumption, hook Hook) (Request, bool, error)
}

// TxStore is a [Store] that can work in the caller's transaction. The Querier
// is used during the call only. After an error from a write the caller must
// roll the transaction back.
type TxStore interface {
	Store
	InsertTx(ctx context.Context, q Querier, r Request, maxPending int, hook Hook) (Request, bool, error)
	GetTx(ctx context.Context, q Querier, id string) (Request, error)
	SaveTx(ctx context.Context, q Querier, r Request, add *Decision, hook Hook) error
	ConsumeTx(ctx context.Context, q Querier, c Consumption, hook Hook) (Request, bool, error)
}
