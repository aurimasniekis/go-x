package auditbuffer

import (
	"bytes"
	"context"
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
// behind it; an event the destination refuses for good becomes dead and does
// not. Delivery is at least once: an event whose outcome was not recorded is
// sent again. Call Run once for a Buffer.
func (b *Buffer) Run(ctx context.Context) error {
	failures := 0
	for {
		published, failed, err := b.relay.Once(ctx)
		if ctx.Err() == nil && published > 0 {
			if _, perr := b.db.Write().ExecContext(ctx, b.sql("DELETE FROM {t} WHERE published_at IS NOT NULL")); perr != nil {
				err = errors.Join(err, fmt.Errorf("delete delivered events: %w", perr))
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("auditbuffer: stopped: %w", ctx.Err())
		}
		b.flushGap(ctx)
		b.observe(ctx)

		var wait time.Duration
		if err == nil && (published == 0 || failed > 0) {
			wait, err = b.untilNext(ctx)
		}
		if err != nil {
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
		case <-b.kick:
		case <-b.clk.After(wait):
		}
	}
}

// untilNext returns how long until the oldest pending event is due.
func (b *Buffer) untilNext(ctx context.Context) (time.Duration, error) {
	var next int64
	err := b.db.Read().QueryRowContext(ctx, b.sql(`SELECT next_attempt_at FROM {t}
WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at, rowid LIMIT 1`)).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return idle, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read next attempt: %w", err)
	}
	return min(max(sqlitedb.FromMillis(next).Sub(b.clk.Now()), 0), idle), nil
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

// publisher passes a message to the destination and tells the writes that
// wait for it.
type publisher struct{ b *Buffer }

// Publish passes m to the destination and records the outcome.
func (p publisher) Publish(ctx context.Context, m outbox.Message) error {
	err := p.b.to.Publish(ctx, m)
	b := p.b
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case err == nil:
		b.delivered++
		b.lastDelivered = b.clk.Now().UTC()
		b.resolveLocked(m.ID, nil)
	case errors.Is(ctx.Err(), context.Canceled):
		// Run is stopping; this says nothing about the destination.
	default:
		b.lastError = strings.ToValidUTF8(err.Error()[:min(len(err.Error()), maxErrorBytes)], "")
		if backoff.IsPermanent(err) {
			b.resolveLocked(m.ID, ErrRefused)
		}
	}
	return err
}

// await registers a wait for the delivery of the event id.
func (b *Buffer) await(id string) chan error {
	ch := make(chan error, 1)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waiters[id] = append(b.waiters[id], ch)
	return ch
}

func (b *Buffer) forget(id string, ch chan error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.Index(b.waiters[id], ch); i >= 0 {
		b.waiters[id] = slices.Delete(b.waiters[id], i, i+1)
	}
	if len(b.waiters[id]) == 0 {
		delete(b.waiters, id)
	}
}

func (b *Buffer) resolveLocked(id string, err error) {
	for _, ch := range b.waiters[id] {
		ch <- err // buffered, and each channel is removed below
	}
	delete(b.waiters, id)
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
