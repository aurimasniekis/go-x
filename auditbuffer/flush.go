package auditbuffer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Flush delivers what is stored now, without waiting for the delay after a
// failed delivery, and returns once nothing is pending, the destination fails
// or ctx ends. Use it to try again when the destination is known to be back,
// and with a deadline to deliver what can be delivered before the application
// stops.
//
// It does the delivering itself, so it works with and without [Buffer.Run].
// The two take turns: Flush first waits for the round Run is in (up to
// [outbox.DefaultBatch] events), Run then waits until Flush returns, and so
// does another Flush, so no event is sent by two of them at once. Flush does
// not call the function of [WithObserver]; read the returned Status.
//
// Events are sent in order and at least once, as by Run, and [Delivered]
// writes waiting for them are answered. Events written while Flush runs are
// delivered too: under writes that never pause it may end only with ctx, so
// stop the writers first when you need everything delivered. A pending gap
// event ([ActionGap]) is stored and delivered when there is room for it. Dead
// events are left alone; an event the destination refuses for good becomes
// dead, and Flush goes on with the next one. Flush never removes or gives up
// an event to finish in time.
//
// The returned [Status] is read when Flush ends, also when it returns an
// error other than one of reading the status: Pending and PendingBytes are
// what is still stored for delivery, Dead what is kept as dead. It is a
// snapshot: writes, Run and other calls can change the figures right after.
//
// It returns nil when it found nothing pending; check Status.Dead, as refused
// events are not delivered. Otherwise it returns an error wrapping:
//   - [ErrNotDelivered] and the destination's error, which can carry content
//     of an event, when a delivery failed: Flush does not try again, and the
//     event is retried by Run, or the next Flush, as usual;
//   - [ErrNotDelivered] and ctx's error when ctx ended first;
//   - the database error.
//
// ctx interrupts a delivery in progress only through the context the
// destination gets: one that ignores it keeps Flush waiting, as it keeps Run.
// An interrupted delivery is not counted as an attempt and may have reached
// the destination; the event stays pending and is sent again. Reading the
// status and storing a gap event are local and are done also after ctx ended.
//
// Do not call Flush from the destination.
func (b *Buffer) Flush(ctx context.Context) (Status, error) {
	err := b.drain(ctx)

	local, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	// The count of lost events is in memory only, so store it if it fits.
	b.flushGap(local)
	st, serr := b.Status(local)
	switch {
	case serr != nil:
		return Status{}, fmt.Errorf("auditbuffer: flush: %w", errors.Join(err, serr))
	case err == nil:
		return st, nil
	case errors.Is(err, ErrNotDelivered) || ctx.Err() == nil:
		return st, fmt.Errorf("auditbuffer: flush: %w", err)
	case st.Pending == 0: // ctx ended with the last delivery
		return st, nil
	}
	return st, fmt.Errorf("auditbuffer: flush: %w: %w", ErrNotDelivered, ctx.Err())
}

// drain runs delivery rounds until nothing is pending.
func (b *Buffer) drain(ctx context.Context) error {
	if err := b.takeTurn(ctx); err != nil {
		return err
	}
	defer b.endTurn()
	// The rounds' context is canceled, never expired, when ctx ends: that is
	// how the publisher tells it from a failure of the destination.
	send, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()

	for ctx.Err() == nil {
		pending, err := b.hasPending(send)
		if err != nil {
			return err
		}
		if !pending {
			if b.pendingGap().count == 0 {
				return nil
			}
			if err := b.submit(send, newRequest()); err != nil {
				return fmt.Errorf("write the gap event: %w", err)
			}
			// There may be no room for it among the dead events.
			if pending, err = b.hasPending(send); err != nil || !pending {
				return err
			}
		}
		if err := b.hasten(send); err != nil {
			return err
		}
		b.setCause(nil)
		_, err = b.round(send)
		if cause := b.failure(); cause != nil {
			return errors.Join(fmt.Errorf("%w: destination failed: %w", ErrNotDelivered, cause), err)
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err() //nolint:wrapcheck // wrapped by Flush
}

// takeTurn waits until no delivery round runs.
func (b *Buffer) takeTurn(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // wrapped by the callers
	}
	select {
	case b.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // wrapped by the callers
	}
}

func (b *Buffer) endTurn() { <-b.turn }

// result of one delivery round.
type delivery struct{ published, failed int }

// round sends one batch and removes what was delivered. The caller has the
// turn.
func (b *Buffer) round(ctx context.Context) (delivery, error) {
	published, failed, err := b.relay.Once(ctx)
	// The relay counts what it recorded, so a repeat counts once.
	b.countDelivered(published)
	// A refusal ends the round, and Once returns no error only if it recorded
	// it. Told before the delete below, which a write need not wait for.
	b.tell(err == nil)
	if ctx.Err() == nil && published > 0 {
		if _, perr := b.db.Write().ExecContext(ctx, b.sql("DELETE FROM {t} WHERE published_at IS NOT NULL")); perr != nil {
			err = errors.Join(err, fmt.Errorf("delete delivered events: %w", perr))
		}
	}
	return delivery{published, failed}, err
}

func (b *Buffer) hasPending(ctx context.Context) (bool, error) {
	var one int
	err := b.db.Read().QueryRowContext(ctx, b.sql("SELECT 1 FROM {t} WHERE published_at IS NULL AND dead_at IS NULL LIMIT 1")).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read pending events: %w", err)
	}
	return true, nil
}

// hasten makes the event at the head of the queue due. A round stops at an
// event that is not due, so doing this for the head before each one is enough.
func (b *Buffer) hasten(ctx context.Context) error {
	_, err := b.db.Write().ExecContext(ctx, b.sql(`UPDATE {t} SET next_attempt_at = ?1
WHERE id = (SELECT id FROM {t} WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at, rowid LIMIT 1)
AND next_attempt_at > ?1`), sqlitedb.Millis(b.clk.Now()))
	if err != nil {
		return fmt.Errorf("reschedule event: %w", err)
	}
	return nil
}

// setCause keeps why the destination failed, for the Flush that has the turn.
func (b *Buffer) setCause(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cause = err
}

func (b *Buffer) failure() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cause
}
