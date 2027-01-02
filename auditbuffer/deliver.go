package auditbuffer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// idle is the longest Run sleeps when nothing is pending; a write wakes it.
const idle = time.Hour

// maxErrorBytes bounds [Status.LastError].
const maxErrorBytes = 500

// Run delivers pending events to the destination, oldest first, until ctx
// ends, and returns an error wrapping ctx's. A failed delivery is retried
// without an end after the delay of [WithPolicy], and holds back the events
// behind it until it is accepted or given up with [Buffer.GiveUp]; an event
// the destination refuses for good becomes dead and does not. Delivery is at
// least once: an event whose outcome was not recorded is sent again, after the
// same delay. Should the clock go back, an event that is due further ahead
// than the policy's longest delay is sent at once. Call Run once for a Buffer.
// [Buffer.Flush] delivers at once; Run waits while it does.
func (b *Buffer) Run(ctx context.Context) error {
	failures := 0
	for {
		sent, err := b.turnRound(ctx)
		published, failed := sent.published, sent.failed
		if ctx.Err() != nil {
			return fmt.Errorf("auditbuffer: stopped: %w", ctx.Err())
		}
		b.flushGap(ctx)
		b.observe(ctx)

		var wait time.Duration
		if err == nil && (published == 0 || failed > 0) {
			wait, err = b.untilNext(ctx)
		}
		// A write does not cut short the delay after an error: the event whose
		// outcome could not be recorded would be sent again with every write.
		kick := b.kick
		if err != nil {
			kick = nil
			failures++
			b.log.Warn("auditbuffer: delivery round failed", "error", err)
			wait = b.policy.Delay(failures, nil)
		} else {
			failures = 0
			if published > 0 && failed == 0 {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("auditbuffer: stopped: %w", ctx.Err())
		case <-kick:
		case <-b.clk.After(wait):
		}
	}
}

// turnRound is a round of Run, which waits while a Flush delivers.
func (b *Buffer) turnRound(ctx context.Context) (delivery, error) {
	if err := b.takeTurn(ctx); err != nil {
		return delivery{}, err
	}
	defer b.endTurn()
	return b.round(ctx)
}

// untilNext returns how long until the oldest pending event is due.
func (b *Buffer) untilNext(ctx context.Context) (time.Duration, error) {
	var (
		id   string
		next int64
	)
	err := b.db.Read().QueryRowContext(ctx, b.sql(`SELECT id, next_attempt_at FROM {t}
WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at, rowid LIMIT 1`)).Scan(&id, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return idle, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read next attempt: %w", err)
	}
	now := b.clk.Now()
	wait := sqlitedb.FromMillis(next).Sub(now)
	if wait <= b.longestDelay() {
		return min(max(wait, 0), idle), nil
	}
	// No delay is that long: the clock went back.
	_, err = b.db.Write().ExecContext(ctx, b.sql("UPDATE {t} SET next_attempt_at = ? WHERE id = ? AND dead_at IS NULL"),
		sqlitedb.Millis(now), id)
	if err != nil {
		return 0, fmt.Errorf("reschedule event: %w", err)
	}
	return 0, nil
}

// longestDelay is the most a failed delivery is put off.
func (b *Buffer) longestDelay() time.Duration {
	if b.policy.Max > 0 {
		return b.policy.Max
	}
	return backoff.DefaultMax
}

func (b *Buffer) countDelivered(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.delivered += uint64(max(n, 0))
}

// wake makes Run look again.
func (b *Buffer) wake() {
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

func (b *Buffer) observe(ctx context.Context) {
	if b.observer == nil {
		return
	}
	st, err := b.Status(ctx)
	if err != nil {
		b.log.Warn("auditbuffer: cannot read status", "error", err)
		return
	}
	b.observer(st)
}

// errPanicked is the cause of a delivery that panicked.
var errPanicked = errors.New("destination panicked")

// publisher passes a message to the destination and keeps its answer for the
// writes that wait for it.
type publisher struct{ b *Buffer }

// answer is what the destination said about one message. The relay records it
// after Publish returned, so the waiting writes are not told from there: a
// caller could act on the answer before the database shows it.
type answer struct {
	msg outbox.Message
	err error
}

// tell answers the writes that wait for the message sent last. The relay has
// recorded its outcome by now, or failed to. An acceptance is true either way.
// A refusal is told only when recorded says the event is stored as dead;
// otherwise it is sent again. The caller has the turn.
func (b *Buffer) tell(recorded bool) {
	a := b.untold
	b.untold = nil
	if a != nil && (a.err == nil || recorded) {
		b.resolve(a.msg, a.err)
	}
}

// Publish passes m to the destination and keeps its answer.
func (p publisher) Publish(ctx context.Context, m outbox.Message) error {
	b := p.b
	// The relay gets here only once it is past the message before.
	b.tell(false)
	defer func() {
		if v := recover(); v != nil {
			b.failed(fmt.Sprintf("destination panicked: %v", v))
			b.setCause(fmt.Errorf("%w: %v", errPanicked, v))
			panic(v) // the relay recovers it and counts the attempt
		}
	}()
	err := b.to.Publish(ctx, m)
	switch {
	case err == nil:
		b.delivery(b.clk.Now().UTC())
		b.untold = &answer{msg: m}
	case errors.Is(ctx.Err(), context.Canceled):
		// Run or Flush is stopping; this says nothing about the destination.
	default:
		b.failed(err.Error())
		if backoff.IsPermanent(err) {
			b.untold = &answer{msg: m, err: ErrRefused}
		} else {
			b.setCause(err)
		}
	}
	return err
}

// delivery keeps the time of the latest accepted delivery.
func (b *Buffer) delivery(at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastDelivered = at
}

// failed keeps the text of the latest failed delivery.
func (b *Buffer) failed(text string) {
	text = strings.ToValidUTF8(text[:min(len(text), maxErrorBytes)], "")
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastError = text
}

// waiter is a Delivered write waiting for its event. It matches the content
// too, because an older event under the same ID may still be on its way.
type waiter struct {
	done    chan error
	sum     [sha256.Size]byte
	anyTime bool // sum is of the event without its time
}

func newWaiter(payload []byte, anyTime bool) *waiter {
	if anyTime {
		payload = timeless(payload)
	}
	return &waiter{done: make(chan error, 1), sum: sha256.Sum256(payload), anyTime: anyTime}
}

// await registers a wait for the delivery of the event with this ID.
func (b *Buffer) await(id string, w *waiter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waiters[id] = append(b.waiters[id], w)
}

func (b *Buffer) forget(id string, w *waiter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keepLocked(id, slices.DeleteFunc(b.waiters[id], func(o *waiter) bool { return o == w }))
}

// resolve answers the writes that wait for the event of m.
func (b *Buffer) resolve(m outbox.Message, err error) {
	full, bare := sha256.Sum256(m.Payload), sha256.Sum256(timeless(m.Payload))
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keepLocked(m.ID, slices.DeleteFunc(b.waiters[m.ID], func(w *waiter) bool {
		sum := full
		if w.anyTime {
			sum = bare
		}
		if w.sum != sum {
			return false
		}
		w.done <- err // buffered, and the waiter is removed here
		return true
	}))
}

// keepLocked sets the waiters left for id. b.mu is held.
func (b *Buffer) keepLocked(id string, left []*waiter) {
	if len(left) == 0 {
		delete(b.waiters, id)
		return
	}
	b.waiters[id] = left
}

// decode reads the event back from a message payload, keeping numbers exact.
func decode(payload []byte, e *audit.Event) error {
	d := json.NewDecoder(bytes.NewReader(payload))
	d.UseNumber()
	if err := d.Decode(e); err != nil {
		return fmt.Errorf("auditbuffer: decode event: %w", err)
	}
	return nil
}
