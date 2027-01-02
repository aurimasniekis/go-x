package oauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Querier is the part of a SQL connection a transactional store needs.
// *sql.DB, *sql.Tx and *sql.Conn satisfy it, and so does the transaction
// type of the sqlitedb module. Every go-x module that writes in the caller's
// transaction declares its own identical interface.
//
// A store never begins, commits or rolls back a transaction on a Querier it
// was given, and never keeps it after the call returns.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxQuerier is a [Querier] that can also defer work until the transaction
// commits. The transaction type of the sqlitedb module satisfies it;
// [NewTxQuerier] adapts a plain *sql.Tx.
//
// The transactional methods of a [Server] take a TxQuerier, because the
// [WithAudit] hook must not run for a transaction that rolls back. The
// callback registered with AfterCommit runs only if the transaction commits,
// and must not block or use the Querier.
type TxQuerier interface {
	Querier
	AfterCommit(f func())
}

// ErrTxUnsupported means a transactional [Server] method was called but the
// configured [Store] does not implement [TxStore]. The server never falls
// back to a write outside the caller's transaction.
var ErrTxUnsupported = errors.New("oauth: store does not support transactions")

// TxStore is an optional [Store] that can also write inside the caller's SQL
// transaction; [WithTransactor] and the transactional [Server] methods
// require it. The methods mirror the plain ones of [Store] and
// [ClientSecretStore] and take the Querier right after ctx. [MemoryStore]
// implements TxStore and ignores q.
//
// Implementations must use q for the whole call, must not begin, commit or
// roll back, and must not keep q afterwards. All other semantics, errors
// included, are those of the plain methods; the reads see the transaction's
// own uncommitted writes, and the methods documented as atomic are atomic
// with respect to other transactions.
//
// PutRequest, ListGrants, Purge and PurgeRequests have no transactional
// form: the first is written by anonymous requests and the purges are
// batched on purpose.
type TxStore[S any] interface {
	Store[S]
	ClientSecretStore

	// PutClientTx is [Store.PutClient] in the caller's transaction.
	PutClientTx(ctx context.Context, q Querier, c Client) error
	// ClientTx is [Store.Client] in the caller's transaction.
	ClientTx(ctx context.Context, q Querier, id string) (Client, error)
	// CountUnusedClientsTx is [Store.CountUnusedClients] in the caller's transaction.
	CountUnusedClientsTx(ctx context.Context, q Querier) (int, error)
	// EvictOldestUnusedTx is [Store.EvictOldestUnused] in the caller's transaction.
	EvictOldestUnusedTx(ctx context.Context, q Querier, n int) error
	// RotateClientSecretTx is [ClientSecretStore.RotateClientSecret] in the caller's transaction.
	RotateClientSecretTx(ctx context.Context, q Querier, id string, digest []byte, oldExpiresAt time.Time) error
	// MarkClientUsedTx is [ClientSecretStore.MarkClientUsed] in the caller's transaction.
	MarkClientUsedTx(ctx context.Context, q Querier, id string, at time.Time) error
	// RequestTx is [Store.Request] in the caller's transaction.
	RequestTx(ctx context.Context, q Querier, digest []byte) (PendingRequest, error)
	// TakeRequestTx is [Store.TakeRequest] in the caller's transaction.
	TakeRequestTx(ctx context.Context, q Querier, digest []byte) (PendingRequest, error)
	// PutCodeTx is [Store.PutCode] in the caller's transaction.
	PutCodeTx(ctx context.Context, q Querier, digest []byte, c CodeRecord) error
	// CodeTx is [Store.Code] in the caller's transaction.
	CodeTx(ctx context.Context, q Querier, digest []byte) (CodeRecord, error)
	// TakeCodeTx is [Store.TakeCode] in the caller's transaction.
	TakeCodeTx(ctx context.Context, q Querier, digest []byte, at time.Time) (CodeRecord, error)
	// PutGrantTx is [Store.PutGrant] in the caller's transaction.
	PutGrantTx(ctx context.Context, q Querier, g Grant[S]) error
	// GrantTx is [Store.Grant] in the caller's transaction.
	GrantTx(ctx context.Context, q Querier, id string) (Grant[S], error)
	// RevokeGrantTx is [Store.RevokeGrant] in the caller's transaction.
	RevokeGrantTx(ctx context.Context, q Querier, id string, at time.Time) error
	// PutTokenTx is [Store.PutToken] in the caller's transaction.
	PutTokenTx(ctx context.Context, q Querier, digest []byte, t TokenRecord) error
	// TokenByDigestTx is [Store.TokenByDigest] in the caller's transaction.
	TokenByDigestTx(ctx context.Context, q Querier, digest []byte) (TokenRecord, error)
	// MarkRefreshUsedTx is [Store.MarkRefreshUsed] in the caller's transaction.
	MarkRefreshUsedTx(ctx context.Context, q Querier, id string, at time.Time) (bool, error)
}

// txQuerier is the [TxQuerier] [NewTxQuerier] returns.
type txQuerier struct {
	Querier
	after func(func())
}

// AfterCommit implements [TxQuerier].
func (t txQuerier) AfterCommit(f func()) { t.after(f) }

// NewTxQuerier makes a [TxQuerier] from q and the function that registers a
// callback to run after the transaction commits. Use it for a *sql.Tx, whose
// commit the caller controls:
//
//	var done []func()
//	tq := oauth.NewTxQuerier(tx, func(f func()) { done = append(done, f) })
//	// ... srv.DecideTx(ctx, tq, handle, decision) ...
//	if err := tx.Commit(); err == nil {
//		for _, f := range done { f() }
//	}
//
// A nil afterCommit runs callbacks at once, which is only right when q is not
// a transaction. It is safe for concurrent use if q and afterCommit are.
func NewTxQuerier(q Querier, afterCommit func(f func())) TxQuerier {
	if afterCommit == nil {
		afterCommit = func(f func()) { f() }
	}
	return txQuerier{Querier: q, after: afterCommit}
}

// TxFunc runs fn in a new write transaction, commits when fn returns nil and
// rolls back otherwise, and returns fn's error or the error of beginning or
// committing. It may run fn again, in a new transaction, after rolling back
// (a busy retry). name says what the transaction does, such as "oauth.token".
// See [WithTransactor].
type TxFunc func(ctx context.Context, name string, fn func(q TxQuerier) error) error

// errNotRun is a [TxFunc] that returned nil without running the function.
var errNotRun = reasonError("oauth: transaction: the transactor did not run the function")

// records is the part of a [Store] a change goes through.
type records[S any] interface {
	PutClient(ctx context.Context, c Client) error
	Client(ctx context.Context, id string) (Client, error)
	CountUnusedClients(ctx context.Context) (int, error)
	EvictOldestUnused(ctx context.Context, n int) error
	Request(ctx context.Context, digest []byte) (PendingRequest, error)
	TakeRequest(ctx context.Context, digest []byte) (PendingRequest, error)
	PutCode(ctx context.Context, digest []byte, c CodeRecord) error
	Code(ctx context.Context, digest []byte) (CodeRecord, error)
	TakeCode(ctx context.Context, digest []byte, at time.Time) (CodeRecord, error)
	PutGrant(ctx context.Context, g Grant[S]) error
	Grant(ctx context.Context, id string) (Grant[S], error)
	RevokeGrant(ctx context.Context, id string, at time.Time) error
	PutToken(ctx context.Context, digest []byte, t TokenRecord) error
	TokenByDigest(ctx context.Context, digest []byte) (TokenRecord, error)
	MarkRefreshUsed(ctx context.Context, id string, at time.Time) (bool, error)
}

// txView is a [TxStore] bound to one transaction.
type txView[S any] struct {
	st TxStore[S]
	q  Querier
}

// PutClient calls PutClientTx.
func (v txView[S]) PutClient(ctx context.Context, c Client) error {
	return v.st.PutClientTx(ctx, v.q, c)
}

// Client calls ClientTx.
func (v txView[S]) Client(ctx context.Context, id string) (Client, error) {
	return v.st.ClientTx(ctx, v.q, id)
}

// CountUnusedClients calls CountUnusedClientsTx.
func (v txView[S]) CountUnusedClients(ctx context.Context) (int, error) {
	return v.st.CountUnusedClientsTx(ctx, v.q)
}

// EvictOldestUnused calls EvictOldestUnusedTx.
func (v txView[S]) EvictOldestUnused(ctx context.Context, n int) error {
	return v.st.EvictOldestUnusedTx(ctx, v.q, n)
}

// RotateClientSecret calls RotateClientSecretTx.
func (v txView[S]) RotateClientSecret(ctx context.Context, id string, digest []byte, oldExpiresAt time.Time) error {
	return v.st.RotateClientSecretTx(ctx, v.q, id, digest, oldExpiresAt)
}

// MarkClientUsed calls MarkClientUsedTx.
func (v txView[S]) MarkClientUsed(ctx context.Context, id string, at time.Time) error {
	return v.st.MarkClientUsedTx(ctx, v.q, id, at)
}

// Request calls RequestTx.
func (v txView[S]) Request(ctx context.Context, digest []byte) (PendingRequest, error) {
	return v.st.RequestTx(ctx, v.q, digest)
}

// TakeRequest calls TakeRequestTx.
func (v txView[S]) TakeRequest(ctx context.Context, digest []byte) (PendingRequest, error) {
	return v.st.TakeRequestTx(ctx, v.q, digest)
}

// PutCode calls PutCodeTx.
func (v txView[S]) PutCode(ctx context.Context, digest []byte, c CodeRecord) error {
	return v.st.PutCodeTx(ctx, v.q, digest, c)
}

// Code calls CodeTx.
func (v txView[S]) Code(ctx context.Context, digest []byte) (CodeRecord, error) {
	return v.st.CodeTx(ctx, v.q, digest)
}

// TakeCode calls TakeCodeTx.
func (v txView[S]) TakeCode(ctx context.Context, digest []byte, at time.Time) (CodeRecord, error) {
	return v.st.TakeCodeTx(ctx, v.q, digest, at)
}

// PutGrant calls PutGrantTx.
func (v txView[S]) PutGrant(ctx context.Context, g Grant[S]) error {
	return v.st.PutGrantTx(ctx, v.q, g)
}

// Grant calls GrantTx.
func (v txView[S]) Grant(ctx context.Context, id string) (Grant[S], error) {
	return v.st.GrantTx(ctx, v.q, id)
}

// RevokeGrant calls RevokeGrantTx.
func (v txView[S]) RevokeGrant(ctx context.Context, id string, at time.Time) error {
	return v.st.RevokeGrantTx(ctx, v.q, id, at)
}

// PutToken calls PutTokenTx.
func (v txView[S]) PutToken(ctx context.Context, digest []byte, t TokenRecord) error {
	return v.st.PutTokenTx(ctx, v.q, digest, t)
}

// TokenByDigest calls TokenByDigestTx.
func (v txView[S]) TokenByDigest(ctx context.Context, digest []byte) (TokenRecord, error) {
	return v.st.TokenByDigestTx(ctx, v.q, digest)
}

// MarkRefreshUsed calls MarkRefreshUsedTx.
func (v txView[S]) MarkRefreshUsed(ctx context.Context, id string, at time.Time) (bool, error) {
	return v.st.MarkRefreshUsedTx(ctx, v.q, id, at)
}

// change is how one server call writes: directly to the store, or through a
// transaction. The plain and the transactional methods share their code by
// taking a change.
type change[S any] struct {
	s  *Server[S]
	st records[S]
	// secrets is nil when the store does not implement [ClientSecretStore].
	secrets ClientSecretStore
	// grants is nil when the store does not implement [GrantStore].
	grants grantWriter
	// managed is nil when the store does not implement
	// [ManagedClientStore].
	managed managedWriter
	// repeats is nil when the store does not implement
	// [RefreshRepeatStore].
	repeats repeatWriter
	inTx    bool
	// q is the caller's or the transactor's querier; nil outside a
	// transaction, and for a memory store called with a nil querier.
	q TxQuerier
	// reused, when set, receives the event of a detected reuse, so that the
	// revocation can be repeated if the transaction fails.
	reused **Event
}

// direct returns the change of a call outside any transaction.
func (s *Server[S]) direct() change[S] {
	secrets, _ := s.st.(ClientSecretStore)
	c := change[S]{s: s, st: s.st, secrets: secrets}
	if gs, ok := s.st.(GrantStore[S]); ok {
		c.grants = gs
	}
	if ms, ok := s.st.(ManagedClientStore); ok {
		c.managed = ms
	}
	if rs, ok := s.st.(RefreshRepeatStore); ok {
		c.repeats = rs
	}
	return c
}

// within returns the change of a call in q's transaction, or
// [ErrTxUnsupported].
func (s *Server[S]) within(q TxQuerier) (change[S], error) {
	ts, ok := s.st.(TxStore[S])
	if !ok {
		return change[S]{}, ErrTxUnsupported
	}
	v := txView[S]{st: ts, q: q}
	c := change[S]{s: s, st: v, secrets: v, inTx: true, q: q}
	if gs, ok := s.st.(GrantStore[S]); ok {
		c.grants = grantTxView[S]{st: gs, q: q}
	}
	if ms, ok := s.st.(ManagedClientStore); ok {
		c.managed = managedTxView{st: ms, q: q}
	}
	if rs, ok := s.st.(RefreshRepeatStore); ok {
		c.repeats = repeatTxView{st: rs, q: q}
	}
	return c, nil
}

// atomically runs fn in one transaction of the [WithTransactor] function, or
// directly without one. The error of fn is returned as it is; fn may run more
// than once, so it must overwrite its results.
func (s *Server[S]) atomically(ctx context.Context, name string, fn func(c change[S]) error) error {
	if s.cfg.transactor == nil {
		return fn(s.direct())
	}
	var ran bool
	var fnErr error
	err := s.cfg.transactor(ctx, name, func(q TxQuerier) error {
		ran = true
		var c change[S]
		if c, fnErr = s.within(q); fnErr == nil {
			fnErr = fn(c)
		}
		return fnErr
	})
	switch {
	case fnErr != nil:
		// Also when the transactor swallowed it: nothing may be reported
		// as done.
		return fnErr
	case err != nil:
		return fmt.Errorf("oauth: transaction: %w", err)
	case !ran:
		return errNotRun
	}
	return nil
}

// changed delivers the event of a stored change: to the [WithAuditTx] hook
// inside the transaction when there is one, else to the [WithAudit] hook (see
// notify). The hook's error must fail the change.
func (c change[S]) changed(ctx context.Context, e Event) error {
	if c.inTx && c.s.cfg.auditTx != nil {
		e.At = c.s.now()
		if err := c.s.cfg.auditTx(ctx, c.q, e); err != nil {
			return fmt.Errorf("audit hook: %w", err)
		}
		return nil
	}
	c.notify(ctx, e)
	return nil
}

// notify delivers an event to the [WithAudit] hook: after the commit in a
// transaction, else at once.
func (c change[S]) notify(ctx context.Context, e Event) {
	hook := c.s.cfg.audit
	if hook == nil {
		return
	}
	if c.q == nil {
		c.s.emit(ctx, e)
		return
	}
	e.At = c.s.now()
	done := context.WithoutCancel(ctx)
	c.q.AfterCommit(func() { hook(done, e) })
}
