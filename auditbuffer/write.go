package auditbuffer

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

const (
	// maxCommit is the most writes one commit holds.
	maxCommit = 256
	// commitTimeout bounds one commit, which no single caller's context may
	// cancel for the others.
	commitTimeout = 30 * time.Second
)

// idGen makes the IDs of events that have none, in creation order.
var idGen = ulid.NewGenerator() //nolint:gochecknoglobals // shared monotonic generator

// request is one write waiting for a commit. A request without a payload
// only asks for the gap event to be written.
type request struct {
	id, action string
	payload    []byte
	reserved   bool
	anyTime    bool // the buffer filled in Time, so it says nothing about the event

	lead chan struct{} // closed when this request must commit the next batch
	done chan struct{} // closed when err and delivered are set

	leader    bool // guarded by Buffer.mu
	settled   bool // the committing writer set err and delivered
	err       error
	delivered bool // an earlier copy of the event was already delivered
}

func newRequest() *request {
	return &request{lead: make(chan struct{}), done: make(chan struct{})}
}

// gap counts events that were not stored.
type gap struct {
	count       uint64
	from, until time.Time
}

// Write stores e in the database and returns once that commit is synced to
// disk. Writers that arrive while a commit is waiting or running share the
// next one. An event without an ID gets "evt_" and a ULID, and one without a
// Time gets the time of the buffer's clock (see [WithClock]) in UTC, so that
// every delivery of it carries the same time: auditchain would otherwise fill
// in its own each time and take a second delivery for another event. At level
// [Delivered] (see [WithLevel]) Write then also waits for the destination,
// which needs [Buffer.Run] to be running, or a [Buffer.Flush] that reaches the
// event in time; events are delivered in order, so it waits behind every older
// pending event.
//
// A Delivered write is answered by what the database already shows. When it
// gets [ErrRefused], the event is stored as dead, so [Buffer.ListDead],
// [Buffer.Requeue] and [Buffer.Discard] find it at once. A refusal that could
// not be recorded is not reported: the event stays pending and is sent again.
// When it gets nil, the destination has accepted the event and the buffer has
// recorded that. Should recording it fail, Write still returns nil, and the
// event stays pending and is sent again. A write waiting for an event that
// [Buffer.GiveUp] makes dead is not told: it waits out its limit and gets
// [ErrNotDelivered] alone.
//
// The event is kept as its JSON form: numbers in Details reach the
// destination as [json.Number], and invalid UTF-8 outside the ID as U+FFFD.
//
// The ID identifies the event, here and at the destination, so never take it
// from untrusted input. Writing an event again with the same ID and content
// while it is still buffered stores nothing and returns as for the first
// write; a repeat without a Time matches whatever time the stored event has.
// Once an event is delivered the buffer forgets it: another event written
// under its ID is stored and sent. auditchain behind [To] refuses it, which
// makes it dead and gives a Delivered write [ErrRefused]. That includes a
// repeat without a Time, which gets a new one: set Time yourself if you may
// write an event again. A destination that compares IDs only drops it as a
// duplicate: Write returns nil for it at either level although the
// destination does not hold its content.
//
// It returns an error wrapping:
//   - [ErrNotStored] when the event was not stored: it could not be encoded,
//     its ID is not valid UTF-8 (also [audit.ErrInvalidEvent]), it is over
//     the limit of [WithMaxEventBytes] (also [ErrTooLarge]), the database no
//     longer syncs every commit (also [ErrNotDurable]) or did not commit it.
//     If the commit did not return at all, because of a panic or
//     [runtime.Goexit] in it, the writers that shared it get this error too
//     and their outcome is unknown: the event may be stored;
//   - [ErrFull] when it does not fit;
//   - ctx's error when ctx ended before the event joined a commit, so that it
//     is not stored (afterwards ctx does not interrupt the commit). Pass
//     [context.WithoutCancel] to record an event also when the caller has
//     gone;
//   - [ErrDuplicate] for another event under a stored ID;
//   - only at level Delivered, [ErrNotDelivered] for an event that is stored,
//     together with [ErrRefused] or ctx's error when that is why. When the
//     wait limit or ctx ends, the destination may have the event all the same.
//
// All but ErrNotDelivered count in [Status.Lost] and in the next gap event.
func (b *Buffer) Write(ctx context.Context, e audit.Event) error {
	if err := ctx.Err(); err != nil {
		b.lose()
		return fmt.Errorf("auditbuffer: write: %w", err)
	}
	if e.ID == "" {
		e.ID, _ = idGen.NewPrefixed(outbox.IDPrefix) // the prefix is a valid constant
	}
	// Encoding would make different such IDs one.
	if !utf8.ValidString(e.ID) {
		b.lose()
		return fmt.Errorf("%w: %w: ID is not valid UTF-8", ErrNotStored, audit.ErrInvalidEvent)
	}
	req := newRequest()
	if e.Time.IsZero() {
		e.Time, req.anyTime = b.clk.Now().UTC(), true
	}
	req.id, req.action = e.ID, e.Action
	req.reserved = b.reserved != nil && b.reserved(e)
	level := Stored
	if b.level != nil {
		level = b.level(e)
	}
	var err error
	if req.payload, err = json.Marshal(e); err != nil {
		b.lose()
		return fmt.Errorf("%w: encode: %w", ErrNotStored, err)
	}
	if size := b.size(req); size > b.maxEventBytes {
		b.lose()
		return fmt.Errorf("%w: %w: %d bytes, limit %d", ErrNotStored, ErrTooLarge, size, b.maxEventBytes)
	}

	var accepted chan error
	if level != Stored {
		// Registered before the commit, so no delivery can be missed.
		w := newWaiter(req.payload, req.anyTime)
		b.await(req.id, w)
		defer b.forget(req.id, w)
		accepted = w.done
	}
	if err := b.submit(ctx, req); err != nil {
		return err
	}
	if level == Stored {
		return nil
	}
	if req.delivered {
		return nil
	}
	if errors.Is(req.err, ErrRefused) {
		return fmt.Errorf("%w: %w", ErrNotDelivered, ErrRefused)
	}
	timer := b.clk.After(b.wait)
	select {
	case err := <-accepted:
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotDelivered, err)
		}
		return nil
	case <-timer:
		return fmt.Errorf("%w: waited %v", ErrNotDelivered, b.wait)
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrNotDelivered, ctx.Err())
	}
}

// size is what the event of req counts against the limits: what its row and
// the index of IDs hold of it. The usage triggers count the same.
func (b *Buffer) size(req *request) int64 {
	return int64(2*len(req.id) + len(b.subject) + len(req.action) + len(req.payload))
}

// submit queues req and waits for its commit, committing itself when no
// other write is doing so. It returns nil when the event is stored.
func (b *Buffer) submit(ctx context.Context, req *request) error {
	b.mu.Lock()
	b.queue = append(b.queue, req)
	if !b.leading {
		b.leading, req.leader = true, true
		close(req.lead)
	}
	b.mu.Unlock()

	select {
	case <-req.lead:
		b.commit(ctx)
	case <-req.done:
	case <-ctx.Done():
		leader, left := b.leave(req)
		if left {
			if req.payload != nil {
				b.lose()
			}
			return fmt.Errorf("auditbuffer: write: %w", ctx.Err())
		}
		if leader {
			b.commit(ctx)
		}
	}
	<-req.done
	if errors.Is(req.err, ErrRefused) {
		return nil // stored
	}
	return req.err
}

// leave takes req out of the queue, unless it has the lead or a commit took
// it already.
func (b *Buffer) leave(req *request) (leader, left bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if req.leader {
		return true, false
	}
	i := slices.Index(b.queue, req)
	if i < 0 {
		return false, false
	}
	b.queue = slices.Delete(b.queue, i, i+1)
	return false, true
}

// round is the work of the writer that has the lead.
type round struct {
	batch           []*request
	now             time.Time // read once, outside every lock
	stored, refused bool
}

// commit writes the queued requests, the caller's first, then hands the lead
// to the first request that arrived since. However it ends, by a panic or
// [runtime.Goexit] too, every request of its batch is answered and the lead
// is handed on.
func (b *Buffer) commit(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	r := &round{}
	defer b.finish(r)
	r.now = b.clk.Now()

	recorded, err := b.transact(ctx, r, func() []*request { return b.take(r) }, true)
	batch := b.take(r)
	// A failure may be one event's doing, so each gets a commit of its own.
	if err == nil || len(batch) == 1 || sqlitedb.IsBusy(err) || errors.Is(err, ErrNotDurable) || ctx.Err() != nil {
		b.settle(r, batch, recorded, err)
		return
	}
	for i := range batch {
		one := batch[i : i+1]
		// Without the gap event, which the next commit writes.
		recorded, err := b.transact(ctx, r, func() []*request { return one }, false)
		b.settle(r, one, recorded, err)
	}
}

// take moves the next batch from the queue to r, once.
func (b *Buffer) take(r *round) []*request {
	if r.batch != nil {
		return r.batch
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(b.queue), maxCommit)
	r.batch = slices.Clone(b.queue[:n])
	b.queue = slices.Delete(b.queue, 0, n)
	return r.batch
}

// transact runs one write transaction. It returns the losses that the gap
// event it committed records.
func (b *Buffer) transact(ctx context.Context, r *round, batch func() []*request, withGap bool) (gap, error) {
	var recorded gap
	err := b.db.Tx(ctx, "auditbuffer.write", func(tx *sqlitedb.Tx) error {
		reqs := batch() // after the wait for the writer, so that more writes share it
		recorded = gap{}
		return b.store(ctx, tx, r.now, reqs, withGap, &recorded)
	})
	if err != nil {
		cause := ErrNotStored
		if sqlitedb.IsFull(err) {
			cause = ErrFull
		}
		return gap{}, fmt.Errorf("%w: %w", cause, err)
	}
	return recorded, nil
}

// settle records how the transaction of reqs ended.
func (b *Buffer) settle(r *round, reqs []*request, recorded gap, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if recorded.count > 0 {
		b.gap.count -= recorded.count
		b.gap.from = recorded.until // for the losses counted since
		b.refusing = false
	}
	for _, q := range reqs {
		if q.settled {
			continue
		}
		q.settled = true
		if err != nil {
			q.err, q.delivered = err, false
		}
		if q.payload == nil {
			continue
		}
		switch {
		case errors.Is(q.err, ErrFull), errors.Is(q.err, ErrNotStored), errors.Is(q.err, ErrDuplicate):
			b.loseLocked(r.now)
			b.refusing = b.refusing || errors.Is(q.err, ErrFull)
			r.refused = true
		case q.err == nil:
			r.stored = true
			if !q.reserved {
				b.refusing = false
			}
		}
	}
}

// finish answers what is left of the batch and hands the lead on. It is
// deferred, so it runs also when the commit did not return.
func (b *Buffer) finish(r *round) {
	batch := b.take(r)
	b.settle(r, batch, gap{}, fmt.Errorf("%w: outcome unknown: the commit did not return", ErrNotStored))
	if r.stored || r.refused {
		b.wake()
	}
	for _, q := range batch {
		close(q.done)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.queue) == 0 {
		b.leading = false
		return
	}
	b.queue[0].leader = true
	close(b.queue[0].lead)
}

// maxPageCount is the largest value SQLite takes for max_page_count.
const maxPageCount = 4294967294

func setPageLimit(ctx context.Context, tx *sqlitedb.Tx, pages int64) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d", pages)); err != nil {
		return fmt.Errorf("set page limit: %w", err)
	}
	return nil
}

// usage is what the undelivered rows take up.
type usage struct{ events, bytes int64 }

// store admits and inserts the events of batch, setting each request's
// outcome. It runs again when the transaction is retried.
func (b *Buffer) store(ctx context.Context, tx *sqlitedb.Tx, now time.Time, batch []*request, withGap bool, recorded *gap) error {
	// The setting belongs to the connection, which the application can reach.
	if err := checkDurable(ctx, tx); err != nil {
		return err
	}
	if err := setPageLimit(ctx, tx, b.maxPages); err != nil {
		return err
	}
	// The connection is shared with delivery, whose updates free space and
	// must not hit the limit.
	defer func() { _ = setPageLimit(context.WithoutCancel(ctx), tx, maxPageCount) }()
	var used usage
	err := tx.QueryRowContext(ctx, b.sql("SELECT events, bytes FROM {t}_usage")).Scan(&used.events, &used.bytes)
	if err != nil {
		return fmt.Errorf("read usage: %w", err)
	}
	if withGap {
		if err := b.storeGap(ctx, tx, now, &used, recorded); err != nil {
			return err
		}
	}
	for _, r := range batch {
		r.err, r.delivered = nil, false
		if r.payload == nil {
			continue
		}
		var (
			stored          []byte
			published, dead sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, b.sql("SELECT payload, published_at, dead_at FROM {t} WHERE id = ?"), r.id).
			Scan(&stored, &published, &dead)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("look up event: %w", err)
		case !sameEvent(stored, r.payload, r.anyTime):
			r.err = fmt.Errorf("%w: %q", ErrDuplicate, r.id)
			continue
		default:
			r.delivered = published.Valid
			if dead.Valid {
				r.err = ErrRefused
			}
			continue
		}
		size := b.size(r)
		if !b.fits(used, size, r.reserved) {
			r.err = fmt.Errorf("%w: %d events and %d bytes held", ErrFull, used.events, used.bytes)
			continue
		}
		if err := b.insert(ctx, tx, now, r); err != nil {
			return err
		}
		used.events++
		used.bytes += size
	}
	return nil
}

// sameEvent reports whether two payloads under one ID hold the same event.
// With anyTime their times are not compared.
func sameEvent(stored, payload []byte, anyTime bool) bool {
	if bytes.Equal(stored, payload) {
		return true
	}
	if !anyTime {
		return false
	}
	return bytes.Equal(timeless(stored), timeless(payload))
}

// timeless returns an encoded event without its time. Bytes that are not a
// JSON object are returned as they are.
func timeless(payload []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return payload
	}
	delete(fields, "time")
	out, err := json.Marshal(fields)
	if err != nil {
		return payload
	}
	return out
}

func (b *Buffer) insert(ctx context.Context, tx *sqlitedb.Tx, now time.Time, r *request) error {
	_, err := outbox.Enqueue(ctx, timed{tx, now},
		outbox.Message{ID: r.id, Subject: b.subject, Type: r.action, Payload: r.payload},
		outbox.WithTable(b.table))
	if err != nil {
		return fmt.Errorf("insert event: %w", err)
	}
	return nil
}

// timed is a transaction whose rows are stamped with the buffer's clock,
// which also decides when they are due.
type timed struct {
	*sqlitedb.Tx
	now time.Time
}

// Now returns the buffer's time for the row.
func (t timed) Now() time.Time { return t.now }

// limits returns what an event may fill the buffer up to.
func (b *Buffer) limits(reserved bool) usage {
	if reserved {
		return usage{b.maxEvents, b.maxBytes}
	}
	share := func(n int64) int64 {
		p := int64(100 - b.reserve)
		return n/100*p + n%100*p/100
	}
	return usage{share(b.maxEvents), share(b.maxBytes)}
}

func (b *Buffer) fits(used usage, size int64, reserved bool) bool {
	l := b.limits(reserved)
	return used.events < l.events && size <= l.bytes-used.bytes
}

// storeGap writes the gap event once there is space again: the buffer is
// empty, or it leaves room for at least one ordinary event.
func (b *Buffer) storeGap(ctx context.Context, tx *sqlitedb.Tx, now time.Time, used *usage, recorded *gap) error {
	lost := b.pendingGap()
	if lost.count == 0 {
		return nil
	}
	details := map[string]any{"count": lost.count}
	for name, at := range map[string]time.Time{"from": lost.from, "until": lost.until} {
		if !at.IsZero() { // zero when the clock did not answer
			details[name] = at.UTC().Format(time.RFC3339Nano)
		}
	}
	e := audit.Event{
		Time:    now.UTC(),
		Action:  ActionGap,
		Outcome: audit.OutcomeFailure,
		Reason:  "events_lost",
		Actor:   audit.Actor{Kind: audit.KindSystem, ID: "auditbuffer"},
		Details: details,
	}
	e.ID, _ = idGen.NewPrefixed(outbox.IDPrefix)
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode gap event: %w", err)
	}
	req := &request{id: e.ID, action: e.Action, payload: payload}
	size := b.size(req)
	l := b.limits(false)
	if used.events > 0 && (used.events+1 >= l.events || size >= l.bytes-used.bytes) {
		return nil
	}
	if err := b.insert(ctx, tx, now, req); err != nil {
		return err
	}
	used.events++
	used.bytes += size
	*recorded = lost
	return nil
}

func (b *Buffer) pendingGap() gap {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gap
}

// lose counts one event that was refused before it was queued.
func (b *Buffer) lose() {
	now := b.clk.Now() // before the lock: it is the caller's code
	func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.loseLocked(now)
	}()
	b.wake()
}

// loseLocked counts one event that was not stored. b.mu is held.
func (b *Buffer) loseLocked(now time.Time) {
	b.lost++
	if b.gap.count == 0 {
		b.gap.from = now
	}
	b.gap.count++
	b.gap.until = now
}

// flushGap writes a pending gap event if it fits, without waiting for the
// next write.
func (b *Buffer) flushGap(ctx context.Context) {
	if b.pendingGap().count == 0 {
		return
	}
	if err := b.submit(ctx, newRequest()); err != nil {
		b.log.Warn("auditbuffer: cannot write the gap event", "error", err)
	}
}
