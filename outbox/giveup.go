package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by [Relay.GiveUp]; test with errors.Is.
var (
	// ErrNotPending means no pending message has the ID: it is published,
	// dead-lettered or unknown.
	ErrNotPending = errors.New("outbox: message is not pending")
	// ErrNotFirst means the message is pending but another one is ahead of it.
	ErrNotFirst = errors.New("outbox: message is not the first pending one")
	// ErrBeingSent means the relay is sending the message right now. Try
	// again in a new transaction.
	ErrBeingSent = errors.New("outbox: message is being sent")
)

// givenUpText starts the last_error of a message given up by hand, and
// lastPublishText joins the latest publish error to it.
const (
	givenUpText     = "given up"
	lastPublishText = "; last publish error: "
)

// GiveUp dead-letters the first pending message by hand, so that the relay
// goes on with the next one. Use it for a message the destination keeps
// refusing, which would otherwise hold back everything behind it until it
// reaches [WithMaxAttempts] or [WithMaxAge]. id must be the first pending
// message in creation order; it may be backing off.
//
// q is the caller's open transaction, as for [Enqueue], so the change commits
// or rolls back together with the caller's own writes, such as an audit row;
// the writer *sql.DB works too. When q has an AfterCommit(func()) method, as
// sqlitedb.Tx does, the relay is woken after the commit; otherwise call
// [Relay.Kick] once the change is committed.
//
// The message gets dead_at, and its last error becomes "given up", followed
// by reason (which may be empty, and is cut to 500 bytes) and by the latest
// publish error if there was one. [Failure.GivenUp] and [Status.GivenUp]
// tell it from a message the relay dead-lettered; [Relay.Requeue] takes it
// back.
//
// It returns an error wrapping [ErrNotPending] when no pending message has
// this ID, [ErrNotFirst] when another pending message is ahead of it,
// [ErrBeingSent] while this Relay is sending it, or could not record the
// outcome of sending it (retry in a new transaction: GiveUp never waits for a
// publish, because the caller's transaction would block the relay from
// recording it), [ErrInvalid] for a nil q, and the
// database error otherwise. After an error nothing was written, so the
// transaction may still be committed.
//
// Call it on the Relay that sends: the protection against giving up a message
// during its publish lives in this value, and another Relay or process does
// not know what it is sending. An earlier attempt that failed, timed out or
// was interrupted may still have reached the destination, and so may one
// whose outcome was lost in a crash: a given-up message may have been
// delivered.
//
// GiveUp is safe for concurrent use as far as q is.
func (r *Relay) GiveUp(ctx context.Context, q Querier, id, reason string) error {
	if q == nil {
		return fmt.Errorf("%w: nil querier", ErrInvalid)
	}
	if !r.beginGiveUp(id) {
		return fmt.Errorf("%w: %q", ErrBeingSent, id)
	}
	defer r.endGiveUp(id)
	text := givenUpText
	if reason != "" {
		text += ": " + truncate(reason, 500)
	}
	// One statement checks and writes, so a refusal writes nothing. A message
	// given up again before any new attempt keeps its publish error, not the
	// earlier reason. next_attempt_at = 0 marks a message given up by hand.
	res, err := q.ExecContext(ctx, r.table.sql(`UPDATE {t} SET dead_at = ?1, next_attempt_at = 0,
last_error = ?2 || CASE
    WHEN last_error = '' THEN ''
    WHEN attempts = 0 AND substr(last_error, 1, length(?4)) = ?4 THEN
        CASE WHEN instr(last_error, ?5) > 0 THEN substr(last_error, instr(last_error, ?5)) ELSE '' END
    ELSE ?5 || last_error
END
WHERE id = ?3 AND published_at IS NULL AND dead_at IS NULL
AND id = (SELECT id FROM {t} WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at, rowid LIMIT 1)`),
		sqlitedb.Millis(r.clk.Now()), text, id, givenUpText, lastPublishText)
	if err != nil {
		return fmt.Errorf("outbox: give up %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("outbox: give up %s: %w", id, err)
	}
	if n == 0 {
		return r.refusal(ctx, q, id)
	}
	if ac, ok := q.(interface{ AfterCommit(func()) }); ok {
		ac.AfterCommit(r.Kick)
	}
	return nil
}

// refusal says why [Relay.GiveUp] changed nothing.
func (r *Relay) refusal(ctx context.Context, q Querier, id string) error {
	var pending bool
	err := q.QueryRowContext(ctx, r.table.sql(`SELECT published_at IS NULL AND dead_at IS NULL FROM {t} WHERE id = ?`), id).Scan(&pending)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && !pending:
		return fmt.Errorf("%w: %q", ErrNotPending, id)
	case err != nil:
		return fmt.Errorf("outbox: give up %s: %w", id, err)
	}
	return fmt.Errorf("%w: %q", ErrNotFirst, id)
}

// How a publish and a GiveUp are kept apart.
//
// Under mu, GiveUp refuses the ID in r.sending and otherwise registers itself
// in r.giving until its statement has run; the relay sets r.sending only for
// an ID that is not registered. So either GiveUp sees the publish, or the
// relay waits for GiveUp's statement. After that statement the caller's
// transaction may still be open, holding the write lock, and reads on another
// connection see the old row. The relay therefore checks with statements that
// need the write lock: a fence before reading a batch, when a GiveUp is not
// yet known to be settled, and a confirmation of a row, when a GiveUp ran or
// started since the batch was read. Without a call to GiveUp neither runs.

// giveUps is the state of GiveUp calls at the time a batch is read.
type giveUps struct {
	calls uint64
	busy  bool
}

func (r *Relay) beginGiveUp(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sending != nil && *r.sending == id {
		return false
	}
	r.giveUpCalls++
	r.giving[id]++
	return true
}

func (r *Relay) endGiveUp(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.giving[id]--; r.giving[id] == 0 {
		delete(r.giving, id)
	}
	close(r.gaveUp)
	r.gaveUp = make(chan struct{})
}

// fence waits, before a batch is read, for any transaction in which an earlier
// GiveUp wrote: it takes the write lock, which such a transaction holds until
// it ends. The caller holds r.round.
func (r *Relay) fence(ctx context.Context) (giveUps, error) {
	r.mu.Lock()
	g := giveUps{calls: r.giveUpCalls, busy: len(r.giving) > 0}
	r.mu.Unlock()
	if !g.busy && g.calls == r.fenced {
		return g, nil
	}
	if _, err := r.stillPending(ctx, ""); err != nil {
		return g, err
	}
	if !g.busy {
		r.fenced = g.calls
	}
	return g, nil
}

// claim marks id as being sent and reports whether it is still pending. g is
// what [Relay.fence] returned before the batch was read. Unless it returns
// true, the mark is cleared again.
func (r *Relay) claim(ctx context.Context, id string, g giveUps) (bool, error) {
	for {
		r.mu.Lock()
		if r.giving[id] == 0 {
			break // still locked
		}
		done := r.gaveUp
		r.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return false, fmt.Errorf("outbox: publish interrupted: %w", ctx.Err())
		}
	}
	r.sending = &id
	confirm := g.busy || r.giveUpCalls != g.calls
	r.mu.Unlock()
	if !confirm {
		return true, nil
	}
	pending, err := r.stillPending(ctx, id)
	if !pending {
		r.sent()
	}
	return pending, err
}

// sent clears the mark of [Relay.claim].
func (r *Relay) sent() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sending = nil
}

// stillPending reports whether id is pending. It changes nothing, but is an
// UPDATE so that it needs the write lock.
func (r *Relay) stillPending(ctx context.Context, id string) (bool, error) {
	res, err := r.db.ExecContext(ctx, r.table.sql(`UPDATE {t} SET attempts = attempts
WHERE id = ? AND published_at IS NULL AND dead_at IS NULL`), id)
	if err != nil {
		return false, fmt.Errorf("outbox: confirm pending: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("outbox: confirm pending: %w", err)
	}
	return n > 0, nil
}
