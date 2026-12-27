package session

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Querier is the part of a SQL connection a transactional store needs.
// *sql.DB, *sql.Tx and *sql.Conn satisfy it, and so does the
// transaction type of the sqlitedb module. Every go-x module that writes
// in the caller's transaction declares its own identical interface.
//
// A store never begins, commits or rolls back a transaction on a
// Querier it was given, and never keeps it after the call returns.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxQuerier is a [Querier] that can also defer work until the
// transaction commits. The transaction type of the sqlitedb module
// satisfies it; [NewTxQuerier] adapts a plain *sql.Tx.
//
// The manager's transactional methods that revoke sessions take a
// TxQuerier, because the revocation signal and the audit event must not
// run for a transaction that rolls back. The callback registered with
// AfterCommit runs only if the transaction commits, and must not block
// or use the Querier. The manager's callbacks run the audit hook, with
// the ctx of the call that registered them, so a hook must not rely on
// that ctx still being alive: the manager detaches it from
// cancellation first ([context.WithoutCancel]).
type TxQuerier interface {
	Querier
	AfterCommit(f func())
}

// ErrTxUnsupported means a transactional [Manager] method was called
// but the configured [Store] does not implement [TxStore]. The manager
// never falls back to a write outside the caller's transaction.
var ErrTxUnsupported = errors.New("session: store does not support transactions")

// TxStore is a [Store] that can also write inside the caller's SQL
// transaction. The methods mirror the plain ones of [Store] and take the
// Querier right after ctx; ByDigestTx exists so that a session written
// in the transaction can be read back and rotated in it. [MemoryStore]
// implements TxStore and ignores q.
//
// Implementations must use q for the whole call, must not begin,
// commit or roll back, and must not keep q afterwards. All other
// semantics, errors included, are those of the plain methods.
type TxStore interface {
	Store
	// CreateTx is [Store.Create] in the caller's transaction.
	CreateTx(ctx context.Context, q Querier, s Session, digest, csrfSecret []byte) error
	// ByDigestTx is [Store.ByDigest] in the caller's transaction, so it
	// sees the transaction's own uncommitted writes.
	ByDigestTx(ctx context.Context, q Querier, digest []byte) (Session, []byte, error)
	// RevokeTx is [Store.Revoke] in the caller's transaction.
	RevokeTx(ctx context.Context, q Querier, digest []byte, reason string, at time.Time) error
	// RevokeIDTx is [Store.RevokeID] in the caller's transaction.
	RevokeIDTx(ctx context.Context, q Querier, userID, id, reason string, at time.Time) error
	// RevokeUserTx is [Store.RevokeUser] in the caller's transaction.
	RevokeUserTx(ctx context.Context, q Querier, userID, exceptID, reason string, at time.Time) (int64, error)
}

// txQuerier is the [TxQuerier] [NewTxQuerier] returns.
type txQuerier struct {
	Querier
	after func(func())
}

// AfterCommit implements [TxQuerier].
func (t txQuerier) AfterCommit(f func()) { t.after(f) }

// NewTxQuerier makes a [TxQuerier] from q and the function that
// registers a callback to run after the transaction commits. Use it for
// a *sql.Tx, whose commit the caller controls:
//
//	var done []func()
//	tq := session.NewTxQuerier(tx, func(f func()) { done = append(done, f) })
//	// ... m.RotateTx(ctx, tq, token, in) ...
//	if err := tx.Commit(); err == nil {
//		for _, f := range done { f() }
//	}
//
// A nil afterCommit runs callbacks at once, which is only right when q
// is not a transaction. It is safe for concurrent use if q and
// afterCommit are.
func NewTxQuerier(q Querier, afterCommit func(f func())) TxQuerier {
	if afterCommit == nil {
		afterCommit = func(f func()) { f() }
	}
	return txQuerier{Querier: q, after: afterCommit}
}

// ops is how one manager call reaches the store: directly, or through
// a caller's transaction.
type ops struct {
	byDigest   func(ctx context.Context, digest []byte) (Session, []byte, error)
	create     func(ctx context.Context, s Session, digest, csrfSecret []byte) error
	revoke     func(ctx context.Context, digest []byte, reason string, at time.Time) error
	revokeID   func(ctx context.Context, userID, id, reason string, at time.Time) error
	revokeUser func(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error)
	// after runs f now, or after the caller's transaction commits.
	after func(f func())
}

// direct returns the ops of a call outside any transaction.
func (m *Manager) direct() ops {
	return ops{
		byDigest: m.st.ByDigest, create: m.st.Create, revoke: m.st.Revoke,
		revokeID: m.st.RevokeID, revokeUser: m.st.RevokeUser,
		after: func(f func()) { f() },
	}
}

// inTx returns the ops of a call in q's transaction, or
// [ErrTxUnsupported]. A nil q means no transaction (memory stores).
func (m *Manager) inTx(q Querier, after func(func())) (ops, error) {
	ts, ok := m.st.(TxStore)
	if !ok {
		return ops{}, ErrTxUnsupported
	}
	if after == nil {
		after = func(f func()) { f() }
	}
	return ops{
		byDigest: func(ctx context.Context, d []byte) (Session, []byte, error) { return ts.ByDigestTx(ctx, q, d) },
		create: func(ctx context.Context, s Session, d, c []byte) error {
			return ts.CreateTx(ctx, q, s, d, c)
		},
		revoke: func(ctx context.Context, d []byte, reason string, at time.Time) error {
			return ts.RevokeTx(ctx, q, d, reason, at)
		},
		revokeID: func(ctx context.Context, userID, id, reason string, at time.Time) error {
			return ts.RevokeIDTx(ctx, q, userID, id, reason, at)
		},
		revokeUser: func(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
			return ts.RevokeUserTx(ctx, q, userID, exceptID, reason, at)
		},
		after: after,
	}, nil
}

// inTxCommit is inTx for a [TxQuerier]: deferred work waits for commit.
func (m *Manager) inTxCommit(q TxQuerier) (ops, error) {
	if q == nil {
		return m.inTx(nil, nil)
	}
	return m.inTx(q, q.AfterCommit)
}

// CreateTx is [Manager.Create] in the caller's transaction: the session
// is written through q and stays or goes with it. It returns
// [ErrTxUnsupported] when the store does not implement [TxStore], and
// the errors of [Manager.Create]. The audit hook runs when the write is
// done, before the caller commits.
func (m *Manager) CreateTx(ctx context.Context, q Querier, in CreateInput) (string, Session, error) {
	o, err := m.inTx(q, nil)
	if err != nil {
		return "", Session{}, err
	}
	return m.create(ctx, in, o)
}

// ValidateTx is [Manager.Validate] in the caller's transaction: the
// session is read through q, so a revocation that committed before the
// transaction took its locks is seen. Use it to make a change only
// while the session that asks for it is live. It does not lock the
// session: see the guide on transactions for databases with concurrent
// writers.
//
// Unlike Validate it does not call the hook of [WithAudit] for a refused
// session: the hook could wait for the connection the transaction holds.
// Record the refusal after the transaction. The function of [WithCheck]
// does run, and must not write to the database or wait for that
// connection.
//
// It returns [ErrTxUnsupported] when the store does not implement
// [TxStore], and the errors of [Manager.Validate].
func (m *Manager) ValidateTx(ctx context.Context, q Querier, token string) (Session, error) {
	o, err := m.inTx(q, nil)
	if err != nil {
		return Session{}, err
	}
	quiet := *m // the same rules, without the audit hook
	quiet.audit = nil
	s, _, err := quiet.check(ctx, token, o.byDigest)
	return s, err
}

// RotateTx is [Manager.Rotate] in the caller's transaction: the new
// session is written and the old one revoked through q, so a rolled
// back transaction keeps the old session. Roll back on any error.
// Revocation signal and audit event wait for the commit (see
// [TxQuerier]). Move whatever else must follow the rotation (such as
// one-time codes bound to the session) in the same transaction.
//
// It returns [ErrTxUnsupported] when the store does not implement
// [TxStore], and the errors of [Manager.Rotate].
func (m *Manager) RotateTx(ctx context.Context, q TxQuerier, token string, in RotateInput) (string, Session, error) {
	o, err := m.inTxCommit(q)
	if err != nil {
		return "", Session{}, err
	}
	return m.rotate(ctx, token, in, o)
}

// RevokeTx is [Manager.Revoke] in the caller's transaction, with signal
// and audit event after the commit. It returns [ErrTxUnsupported] when
// the store does not implement [TxStore].
func (m *Manager) RevokeTx(ctx context.Context, q TxQuerier, token, reason string) error {
	o, err := m.inTxCommit(q)
	if err != nil {
		return err
	}
	return m.revokeToken(ctx, token, reason, o)
}

// RevokeIDTx is [Manager.RevokeID] in the caller's transaction, with
// signal and audit event after the commit. It returns
// [ErrTxUnsupported] when the store does not implement [TxStore].
func (m *Manager) RevokeIDTx(ctx context.Context, q TxQuerier, userID, id, reason string) error {
	o, err := m.inTxCommit(q)
	if err != nil {
		return err
	}
	return m.revokeID(ctx, userID, id, reason, o)
}

// RevokeIDReportTx is [Manager.RevokeIDReport] in the caller's
// transaction, with signal and audit event after the commit. The result
// holds only if the transaction commits.
//
// It returns [ErrTxUnsupported] when the store does not implement
// [TxStore], [ErrReportUnsupported] when it does not implement
// [ReportTxStore], and the errors of [Manager.RevokeIDReport].
func (m *Manager) RevokeIDReportTx(ctx context.Context, q TxQuerier, userID, id, reason string) (bool, error) {
	o, err := m.inTxCommit(q)
	if err != nil {
		return false, err
	}
	rs, ok := m.st.(ReportTxStore)
	if !ok {
		return false, ErrReportUnsupported
	}
	return m.endID(ctx, userID, id, reason, o.after,
		func(ctx context.Context, userID, id, reason string, at time.Time) (bool, error) {
			return rs.RevokeIDReportTx(ctx, q, userID, id, reason, at)
		})
}

// RevokeUserTx is [Manager.RevokeUser] in the caller's transaction,
// with signal and audit event after the commit. It returns
// [ErrTxUnsupported] when the store does not implement [TxStore].
func (m *Manager) RevokeUserTx(ctx context.Context, q TxQuerier, userID, exceptID, reason string) (int64, error) {
	o, err := m.inTxCommit(q)
	if err != nil {
		return 0, err
	}
	return m.revokeUser(ctx, userID, exceptID, reason, o)
}
