package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Failure is an unpublished message that has failed at least once.
type Failure struct {
	// ID, Subject and Type identify the message.
	ID, Subject, Type string
	// Attempts is how many publish attempts failed.
	Attempts int
	// LastError is the error of the latest failed attempt.
	LastError string
	// CreatedAt is when the message was enqueued.
	CreatedAt time.Time
	// DeadAt is when the message was dead-lettered; zero while it still
	// retries.
	DeadAt time.Time
	// GivenUp is true for a dead message that was given up with
	// [Relay.GiveUp]; LastError then holds the reason.
	GivenUp bool
}

// Status is a snapshot of the outbox for health checks and dashboards. Time
// fields are zero when they do not apply.
type Status struct {
	// Pending counts messages waiting to be published, including Retrying.
	Pending int64
	// Retrying counts pending messages that failed at least once.
	Retrying int64
	// Dead counts dead-lettered messages; [Relay.ListDead] lists them.
	Dead int64
	// GivenUp counts the dead messages given up with [Relay.GiveUp]. They are
	// part of Dead.
	GivenUp int64
	// Published counts published messages not yet purged.
	Published int64
	// Lag is the age of the oldest pending message on the relay's clock;
	// zero when nothing is pending.
	Lag time.Duration
	// OldestPendingAt is when the oldest pending message was enqueued.
	OldestPendingAt time.Time
	// LastPublishedAt is when the latest retained message was published.
	LastPublishedAt time.Time
	// PublishedSinceStart and FailedSinceStart count this Relay's publish
	// attempts since it was created.
	PublishedSinceStart, FailedSinceStart int64
	// LastError and LastErrorAt describe the latest failed attempt of this
	// Relay.
	LastError   string
	LastErrorAt time.Time
	// RecentFailures lists up to ten unpublished messages that have an
	// error, newest first. Messages given up with [Relay.GiveUp] are left out.
	RecentFailures []Failure
}

// Status reads the counts and recent failures from the database and the
// since-start counters from the relay. It returns the database error.
func (r *Relay) Status(ctx context.Context) (Status, error) {
	var (
		st              Status
		oldest, lastPub sql.NullInt64
	)
	// One indexed query per figure: each hits a partial index.
	for _, q := range []struct {
		dst *int64
		sql string
	}{
		{&st.Pending, r.table.sql(`SELECT COUNT(*) FROM {t} WHERE published_at IS NULL AND dead_at IS NULL`)},
		{&st.Retrying, r.table.sql(`SELECT COUNT(*) FROM {t} WHERE published_at IS NULL AND dead_at IS NULL AND attempts > 0`)},
		{&st.Dead, r.table.sql(`SELECT COUNT(*) FROM {t} WHERE dead_at IS NOT NULL`)},
		{&st.GivenUp, r.table.sql(`SELECT COUNT(*) FROM {t} WHERE dead_at IS NOT NULL AND next_attempt_at = 0`)},
		{&st.Published, r.table.sql(`SELECT COUNT(*) FROM {t} WHERE published_at IS NOT NULL`)},
	} {
		if err := r.db.QueryRowContext(ctx, q.sql).Scan(q.dst); err != nil {
			return Status{}, fmt.Errorf("outbox: read status: %w", err)
		}
	}
	err := r.db.QueryRowContext(ctx, r.table.sql(`SELECT MIN(created_at) FROM {t} WHERE published_at IS NULL AND dead_at IS NULL`)).Scan(&oldest)
	if err == nil {
		err = r.db.QueryRowContext(ctx, r.table.sql(`SELECT MAX(published_at) FROM {t} WHERE published_at IS NOT NULL`)).Scan(&lastPub)
	}
	if err != nil {
		return Status{}, fmt.Errorf("outbox: read status: %w", err)
	}
	if oldest.Valid {
		st.OldestPendingAt = sqlitedb.FromMillis(oldest.Int64)
		st.Lag = max(r.clk.Now().Sub(st.OldestPendingAt), 0)
	}
	if lastPub.Valid {
		st.LastPublishedAt = sqlitedb.FromMillis(lastPub.Int64)
	}
	rs, err := r.db.QueryContext(ctx, r.table.sql(`SELECT id, subject, type, attempts, last_error, created_at, dead_at, next_attempt_at FROM {t}
WHERE published_at IS NULL AND last_error <> '' AND (dead_at IS NULL OR next_attempt_at <> 0) ORDER BY created_at DESC, rowid DESC LIMIT ?`), recentFailures)
	if err != nil {
		return Status{}, fmt.Errorf("outbox: read failures: %w", err)
	}
	if st.RecentFailures, err = scanFailures(rs); err != nil {
		return Status{}, fmt.Errorf("outbox: read failures: %w", err)
	}
	r.mu.Lock()
	st.PublishedSinceStart, st.FailedSinceStart, st.LastError, st.LastErrorAt = r.published, r.failed, r.lastErr, r.lastErrAt
	r.mu.Unlock()
	return st, nil
}

// ErrNotFound is returned, wrapped, by [Relay.Requeue] when no dead-lettered
// message has the given ID.
var ErrNotFound = errors.New("outbox: dead message not found")

// Requeue gives the dead-lettered message id a fresh start: it becomes
// pending again with zero attempts and due now, and is no longer marked as
// given up. Its place in the order comes from its creation time, so it is
// normally the first again: the next round publishes it, and it holds back
// the messages behind it until it publishes or dies. Its age limit counts from enqueue, so a message already older than
// [WithMaxAge] is dead-lettered again by its next failure. It returns an
// error wrapping [ErrNotFound] when id is not dead-lettered, and the
// database error otherwise. The message keeps its last error, so it stays in
// [Status.RecentFailures] (with zero attempts) until it publishes. Call
// [Relay.Kick] afterwards to publish at once.
func (r *Relay) Requeue(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, r.table.sql(`UPDATE {t} SET dead_at = NULL, attempts = 0, next_attempt_at = ?
WHERE id = ? AND dead_at IS NOT NULL`), sqlitedb.Millis(r.clk.Now()), id)
	if err != nil {
		return fmt.Errorf("outbox: requeue %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return nil
}

// RequeueDead requeues every dead-lettered message as [Relay.Requeue] does
// and returns how many there were, those given up with [Relay.GiveUp]
// included. They go back to their places by creation time, ahead of newer
// messages. It returns the database error.
func (r *Relay) RequeueDead(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, r.table.sql(`UPDATE {t} SET dead_at = NULL, attempts = 0, next_attempt_at = ?
WHERE dead_at IS NOT NULL`), sqlitedb.Millis(r.clk.Now()))
	if err != nil {
		return 0, fmt.Errorf("outbox: requeue dead: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("outbox: requeue dead: %w", err)
	}
	return n, nil
}

// PurgeOption configures [Relay.Purge].
type PurgeOption func(*purgeConfig)

type purgeConfig struct{ keepDead bool }

// KeepDead makes [Relay.Purge] delete only published messages and leave
// dead-lettered ones in the table, where [Relay.Status],
// [Relay.ListDead] and [Relay.Requeue] can still reach them. Dead rows then stay until [Relay.Requeue]
// or a purge without KeepDead removes them.
func KeepDead() PurgeOption { return func(c *purgeConfig) { c.keepDead = true } }

// Purge deletes published and dead-lettered messages that were published or
// dead-lettered more than olderThan before the relay's clock, and returns how
// many it deleted. The retention counts from that moment, not from enqueue.
// Pending messages are never deleted. With [KeepDead] dead-lettered messages
// are never deleted either, only published ones. It returns the database
// error.
func (r *Relay) Purge(ctx context.Context, olderThan time.Duration, opts ...PurgeOption) (int64, error) {
	var cfg purgeConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	cutoff := sqlitedb.Millis(r.clk.Now().Add(-olderThan))
	q := `DELETE FROM {t}
WHERE (published_at IS NOT NULL OR dead_at IS NOT NULL) AND COALESCE(published_at, dead_at) < ?`
	if cfg.keepDead {
		q = `DELETE FROM {t} WHERE published_at IS NOT NULL AND published_at < ?`
	}
	res, err := r.db.ExecContext(ctx, r.table.sql(q), cutoff)
	if err != nil {
		return 0, fmt.Errorf("outbox: purge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("outbox: purge: %w", err)
	}
	return n, nil
}
