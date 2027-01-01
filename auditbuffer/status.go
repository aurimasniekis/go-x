package auditbuffer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Status is for metrics and alerts. Alert when Lost grows, Full or Dead is
// set, and when Oldest, HeadAttempts or PendingBytes grows large.
type Status struct {
	// Pending and PendingBytes are the events waiting for delivery and
	// their size, counted as for [WithMaxBytes].
	Pending, PendingBytes int64
	Dead                  int64 // refused by the destination for good; kept
	// Lost counts the writes that did not store their event since start: full,
	// refused, failed or abandoned by their context. It includes writes whose
	// outcome is unknown (see [ErrNotStored]) and events refused with
	// [ErrDuplicate].
	Lost      uint64
	Delivered uint64 // recorded as delivered since start
	Discarded uint64 // dead events deleted by [Buffer.Discard] since start
	// Oldest is the age of the oldest pending event. Should the clock have
	// gone back past the time it was written, it is the distance between the
	// two, so that it does not read as zero.
	Oldest time.Duration
	// HeadID and HeadAttempts are the pending event that is sent next and how
	// often it failed. The others wait for it; see [Buffer.GiveUp].
	HeadID        string
	HeadAttempts  int
	LastDelivered time.Time // zero when nothing was delivered since start
	// LastError is the latest failed delivery since start, cut to 500 bytes.
	// It is the destination's own text, so it can carry content of an event:
	// treat it as you treat the events.
	LastError string
	// Full is true while ordinary events are refused: the limits without the
	// reserve are reached, or an event did not fit and none was stored since.
	Full bool
}

// Status reads the counts from the database and the since-start figures from
// the buffer. It returns the database error.
func (b *Buffer) Status(ctx context.Context) (Status, error) {
	var (
		st     Status
		used   usage
		deadB  int64
		oldest sql.NullInt64
	)
	err := b.db.ReadTx(ctx, "auditbuffer.status", func(tx *sqlitedb.Tx) error {
		err := tx.QueryRowContext(ctx, b.sql("SELECT events, bytes FROM {t}_usage")).Scan(&used.events, &used.bytes)
		if err != nil {
			return fmt.Errorf("read usage: %w", err)
		}
		err = tx.QueryRowContext(ctx, b.sql("SELECT COUNT(*), COALESCE(SUM("+rowSize+"), 0) FROM {t} WHERE dead_at IS NOT NULL")).
			Scan(&st.Dead, &deadB)
		if err != nil {
			return fmt.Errorf("count dead events: %w", err)
		}
		err = tx.QueryRowContext(ctx, b.sql(`SELECT id, attempts, created_at FROM {t}
WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at, rowid LIMIT 1`)).Scan(&st.HeadID, &st.HeadAttempts, &oldest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read oldest event: %w", err)
		}
		return nil
	})
	if err != nil {
		return Status{}, fmt.Errorf("auditbuffer: read status: %w", err)
	}
	st.Pending, st.PendingBytes = used.events-st.Dead, used.bytes-deadB
	if oldest.Valid {
		st.Oldest = b.clk.Now().Sub(sqlitedb.FromMillis(oldest.Int64)).Abs()
	}
	l := b.limits(false)
	b.mu.Lock()
	defer b.mu.Unlock()
	st.Lost, st.Delivered, st.Discarded = b.lost, b.delivered, b.discarded
	st.LastDelivered, st.LastError = b.lastDelivered, b.lastError
	st.Full = used.events >= l.events || used.bytes >= l.bytes || b.refusing
	return st, nil
}

// Requeue makes every dead event pending again, in its old place by age, and
// returns how many there were. Use it after the destination was fixed. It
// returns the database error.
func (b *Buffer) Requeue(ctx context.Context) (int64, error) {
	n, err := b.relay.RequeueDead(ctx)
	if err != nil {
		return 0, fmt.Errorf("auditbuffer: requeue: %w", err)
	}
	b.wake()
	return n, nil
}

// GiveUp makes the event at the head of the queue dead by hand, so that
// delivery goes on with the next one. Use it for an event the destination
// never accepts: one that fails, times out or panics every time without being
// refused for good, and so holds back everything behind it. The event is
// kept, counts in [Status.Dead] and against the limits, is listed with reason
// by [Buffer.ListDead] and can be sent again with [Buffer.Requeue]. An earlier
// attempt may have reached the destination. The call is logged (see
// [WithLogger]).
//
// id is [Status.HeadID]. It returns an error wrapping [ErrInvalidOption] for
// an empty reason, [outbox.ErrNotPending] when no pending event has the ID,
// [outbox.ErrNotFirst] when another is ahead of it, [outbox.ErrBeingSent]
// while it is being sent or when the outcome of sending it could not be
// recorded (try again), and the database error otherwise.
func (b *Buffer) GiveUp(ctx context.Context, id, reason string) error {
	if reason == "" {
		return fmt.Errorf("auditbuffer: give up: %w: empty reason", ErrInvalidOption)
	}
	ctx, cancel, err := uncancelled(ctx)
	if err != nil {
		return fmt.Errorf("auditbuffer: give up: %w", err)
	}
	defer cancel()
	if err := b.relay.GiveUp(ctx, b.db.Write(), id, reason); err != nil {
		return fmt.Errorf("auditbuffer: give up: %w", err)
	}
	b.log.Warn("auditbuffer: event given up", "id", id, "reason", reason)
	b.wake()
	return nil
}

// ListDead returns one page of the dead events, the latest first: those the
// destination refused and those given up. Their LastError can carry content of
// an event (see [Status.LastError]). It returns the errors of
// [outbox.Relay.ListDead].
func (b *Buffer) ListDead(ctx context.Context, o outbox.ListDeadOptions) (outbox.DeadPage, error) {
	p, err := b.relay.ListDead(ctx, o)
	if err != nil {
		return outbox.DeadPage{}, fmt.Errorf("auditbuffer: list dead: %w", err)
	}
	return p, nil
}

// Discard deletes one dead event for good and frees its room. Dead events
// count against the limits, so without it or [Buffer.Requeue] they can fill
// the buffer. The event is gone: no gap event records it. What remains is the
// count in [Status.Discarded], since start and in memory only, and the log
// entry with reason (see [WithLogger]), so keep what you need from it first.
//
// It returns an error wrapping [ErrInvalidOption] for an empty reason,
// [ErrNotDead] when no dead event has the ID, and the database error
// otherwise.
func (b *Buffer) Discard(ctx context.Context, id, reason string) error {
	if reason == "" {
		return fmt.Errorf("auditbuffer: discard: %w: empty reason", ErrInvalidOption)
	}
	ctx, cancel, err := uncancelled(ctx)
	if err != nil {
		return fmt.Errorf("auditbuffer: discard: %w", err)
	}
	defer cancel()
	res, err := b.db.Write().ExecContext(ctx, b.sql("DELETE FROM {t} WHERE id = ? AND dead_at IS NOT NULL"), id)
	if err != nil {
		return fmt.Errorf("auditbuffer: discard: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("auditbuffer: discard: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %q", ErrNotDead, id)
	}
	b.countDiscarded()
	b.log.Warn("auditbuffer: dead event discarded", "id", id, "reason", reason)
	b.wake()
	return nil
}

func (b *Buffer) countDiscarded() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.discarded++
}

// uncancelled returns a context for a change that is logged: once started,
// ctx no longer interrupts it, so that a change cannot happen and be reported
// and logged as failed. It returns ctx's error when ctx has ended already.
func uncancelled(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err //nolint:wrapcheck // wrapped by the callers
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	return ctx, cancel, nil
}
