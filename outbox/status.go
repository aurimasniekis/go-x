package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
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
}

// Status is a snapshot of the outbox for health checks and dashboards. Time
// fields are zero when they do not apply.
type Status struct {
	// Pending counts messages waiting to be published, including Retrying.
	Pending int64
	// Retrying counts pending messages that failed at least once.
	Retrying int64
	// Dead counts dead-lettered messages.
	Dead int64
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
	// error, newest first.
	RecentFailures []Failure
}

// Status reads the counts and recent failures from the database and the
// since-start counters from the relay. It returns the database error.
func (r *Relay) Status(ctx context.Context) (Status, error) {
	var (
		st              Status
		oldest, lastPub sql.NullInt64
	)
	err := r.db.QueryRowContext(ctx, `SELECT
  COALESCE(SUM(published_at IS NULL AND dead_at IS NULL), 0),
  COALESCE(SUM(published_at IS NULL AND dead_at IS NULL AND attempts > 0), 0),
  COALESCE(SUM(dead_at IS NOT NULL), 0),
  COALESCE(SUM(published_at IS NOT NULL), 0),
  MIN(CASE WHEN published_at IS NULL AND dead_at IS NULL THEN created_at END),
  MAX(published_at)
FROM outbox`).Scan(&st.Pending, &st.Retrying, &st.Dead, &st.Published, &oldest, &lastPub)
	if err != nil {
		return Status{}, fmt.Errorf("outbox: read status: %w", err)
	}
	if oldest.Valid {
		st.OldestPendingAt = time.UnixMicro(oldest.Int64).UTC()
		st.Lag = max(r.clk.Now().Sub(st.OldestPendingAt), 0)
	}
	if lastPub.Valid {
		st.LastPublishedAt = time.UnixMicro(lastPub.Int64).UTC()
	}
	rs, err := r.db.QueryContext(ctx, `SELECT id, subject, type, attempts, last_error, created_at, dead_at FROM outbox
WHERE published_at IS NULL AND last_error <> '' ORDER BY created_at DESC, rowid DESC LIMIT ?`, recentFailures)
	if err != nil {
		return Status{}, fmt.Errorf("outbox: read failures: %w", err)
	}
	defer func() { _ = rs.Close() }() // a read-only result set; Err below reports failures
	for rs.Next() {
		var (
			f       Failure
			created int64
			dead    sql.NullInt64
		)
		if err := rs.Scan(&f.ID, &f.Subject, &f.Type, &f.Attempts, &f.LastError, &created, &dead); err != nil {
			return Status{}, fmt.Errorf("outbox: scan failure: %w", err)
		}
		f.CreatedAt = time.UnixMicro(created).UTC()
		if dead.Valid {
			f.DeadAt = time.UnixMicro(dead.Int64).UTC()
		}
		st.RecentFailures = append(st.RecentFailures, f)
	}
	if err := rs.Err(); err != nil {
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
// pending again with zero attempts, due now, and the next round publishes it.
// Its age limit counts from enqueue, so a message already older than
// [WithMaxAge] is dead-lettered again by its next failure. It returns an
// error wrapping [ErrNotFound] when id is not dead-lettered, and the
// database error otherwise. Call [Relay.Kick] afterwards to publish at once.
func (r *Relay) Requeue(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE outbox SET dead_at = NULL, attempts = 0, next_attempt_at = ?
WHERE id = ? AND dead_at IS NOT NULL`, r.clk.Now().UnixMicro(), id)
	if err != nil {
		return fmt.Errorf("outbox: requeue %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return nil
}

// RequeueDead requeues every dead-lettered message as [Relay.Requeue] does
// and returns how many there were. It returns the database error.
func (r *Relay) RequeueDead(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE outbox SET dead_at = NULL, attempts = 0, next_attempt_at = ?
WHERE dead_at IS NOT NULL`, r.clk.Now().UnixMicro())
	if err != nil {
		return 0, fmt.Errorf("outbox: requeue dead: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("outbox: requeue dead: %w", err)
	}
	return n, nil
}

// Purge deletes published and dead-lettered messages that were enqueued more
// than olderThan before the relay's clock, and returns how many it deleted.
// Pending messages are never deleted. It returns the database error.
func (r *Relay) Purge(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := r.clk.Now().Add(-olderThan).UnixMicro()
	res, err := r.db.ExecContext(ctx, `DELETE FROM outbox
WHERE (published_at IS NOT NULL OR dead_at IS NOT NULL) AND created_at < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("outbox: purge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("outbox: purge: %w", err)
	}
	return n, nil
}
