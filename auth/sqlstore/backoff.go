package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// BackoffStore keeps [ratelimit.BackoffState] values in the auth_login_throttle
// table. It implements [ratelimit.BackoffStore] and [ratelimit.TxStore], so
// throttling survives restarts, is shared by every process using the
// database, and can commit or roll back with the caller's transaction.
// Create it with [Backoff].
//
// Each Update reads the key's row, applies [ratelimit.BackoffUpdate.Apply]
// and writes the result inside one write transaction (the database has a
// single writer), so concurrent updates never lose a change. Keys are
// opaque strings. Rows decay in the [ratelimit.Backoff] but are only
// removed by Reset or [BackoffStore.Prune] (see [Purge]). A BackoffStore is
// safe for concurrent use.
type BackoffStore struct {
	db *sqlitedb.DB
	t  Tables
}

var _ ratelimit.TxStore = BackoffStore{}

// Backoff returns the backoff store over db, whose tables must exist (see [Install] and [Schema]). Pass the
// same [WithTables] option to every call that touches the tables; an invalid
// table name panics, as does a nil db.
// Pass the store to [ratelimit.NewBackoff].
func Backoff(db *sqlitedb.DB, opts ...Option) BackoffStore {
	if db == nil {
		panic("sqlstore: Backoff: nil database")
	}
	return BackoffStore{db: db, t: mustTables("Backoff", opts)}
}

// Get implements [ratelimit.BackoffStore].
func (st BackoffStore) Get(ctx context.Context, key string) (ratelimit.BackoffState, bool, error) {
	var (
		bs    ratelimit.BackoffState
		found bool
	)
	err := read(ctx, st.db, "backoff.get", func(q querier) error {
		var err error
		bs, found, err = getBackoff(ctx, q, st.t.LoginThrottle, key)
		return err
	})
	return bs, found, err
}

// GetTx implements [ratelimit.TxStore] in the transaction q.
func (st BackoffStore) GetTx(ctx context.Context, q ratelimit.Querier, key string) (ratelimit.BackoffState, bool, error) {
	bs, found, err := getBackoff(ctx, q, st.t.LoginThrottle, key)
	return bs, found, wrap("backoff.get", err)
}

func getBackoff(ctx context.Context, q querier, tbl string, key string) (ratelimit.BackoffState, bool, error) {
	var (
		bs                   ratelimit.BackoffState
		lastFailure, lastTry int64
	)
	err := q.QueryRowContext(ctx, `SELECT failures, last_failure_at, pending, last_attempt_at, started
		FROM `+tbl+` WHERE key = ?`, key).Scan(&bs.Failures, &lastFailure, &bs.Pending, &lastTry, &bs.Started)
	if errors.Is(err, sql.ErrNoRows) {
		return ratelimit.BackoffState{}, false, nil
	}
	if err != nil {
		return ratelimit.BackoffState{}, false, err //nolint:wrapcheck // wrapped by the caller
	}
	bs.LastFailure, bs.LastAttempt = fromMillis(lastFailure), fromMillis(lastTry)
	return bs, true, nil
}

// Update implements [ratelimit.BackoffStore] atomically.
func (st BackoffStore) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	var bs ratelimit.BackoffState
	err := write(ctx, st.db, "backoff.update", func(q querier) error {
		var err error
		bs, err = updateBackoff(ctx, q, st.t.LoginThrottle, key, u)
		return err
	})
	if err != nil {
		return ratelimit.BackoffState{}, err // bs may not have been stored
	}
	return bs, nil
}

// UpdateTx implements [ratelimit.TxStore] in the transaction q. The change is
// atomic because q is a write transaction of the single-writer database.
func (st BackoffStore) UpdateTx(ctx context.Context, q ratelimit.Querier, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	bs, err := updateBackoff(ctx, q, st.t.LoginThrottle, key, u)
	return bs, wrap("backoff.update", err)
}

func updateBackoff(ctx context.Context, q querier, tbl string, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	cur, found, err := getBackoff(ctx, q, tbl, key)
	if err != nil {
		return ratelimit.BackoffState{}, err
	}
	next := u.Apply(cur, found)
	_, err = q.ExecContext(ctx, `INSERT INTO `+tbl+` (key, failures, last_failure_at, pending, last_attempt_at, started)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET failures = excluded.failures, last_failure_at = excluded.last_failure_at,
			pending = excluded.pending, last_attempt_at = excluded.last_attempt_at, started = excluded.started`,
		key, next.Failures, millis(next.LastFailure), next.Pending, millis(next.LastAttempt), next.Started)
	if err != nil {
		return ratelimit.BackoffState{}, err
	}
	return next, nil
}

// Reset implements [ratelimit.BackoffStore].
func (st BackoffStore) Reset(ctx context.Context, key string) error {
	return write(ctx, st.db, "backoff.reset", func(q querier) error { return resetBackoff(ctx, q, st.t.LoginThrottle, key) })
}

// ResetTx implements [ratelimit.TxStore] in the transaction q.
func (st BackoffStore) ResetTx(ctx context.Context, q ratelimit.Querier, key string) error {
	return wrap("backoff.reset", resetBackoff(ctx, q, st.t.LoginThrottle, key))
}

func resetBackoff(ctx context.Context, q querier, tbl string, key string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM `+tbl+` WHERE key = ?`, key)
	return err
}

// Prune deletes every state whose last failure and last attempt are both
// before cutoff and returns how many it deleted. With a [ratelimit.Backoff]
// using the default decay, Prune(ctx, now.Add(-ratelimit.DefaultDecay)) drops
// only states the Backoff would forget anyway.
func (st BackoffStore) Prune(ctx context.Context, cutoff time.Time) (int64, error) {
	return deleteBatched(ctx, st.db, "backoff.prune", st.t.LoginThrottle,
		`last_failure_at < ? AND last_attempt_at < ?`, millis(cutoff), millis(cutoff))
}
