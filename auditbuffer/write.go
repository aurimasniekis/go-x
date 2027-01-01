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

	lead chan struct{} // closed when this request must commit the next batch
	done chan struct{} // closed when err and delivered are set

	leader    bool // guarded by Buffer.mu
	err       error
	delivered bool // an earlier copy of the event was already delivered
}

func newRequest() *request {
	return &request{lead: make(chan struct{}), done: make(chan struct{})}
}

// gap counts refused events.
type gap struct {
	count       uint64
	from, until time.Time
}

// Write stores e in the database and returns once that commit is synced to
// disk. Writers that arrive while a commit is waiting or running share the
// next one. An event without an ID gets "evt_" and a ULID. At level
// [Delivered] (see [WithLevel]) Write then also waits for the destination,
// which needs [Buffer.Run] to be running; events are delivered in order, so
// it waits behind every older pending event.
//
// The event is kept as its JSON form: numbers in Details reach the
// destination as [json.Number], and invalid UTF-8 as U+FFFD.
//
// Writing an event again with the same ID and content while it is still
// buffered stores nothing and returns as for the first write.
//
// It returns an error wrapping [ErrFull] or [ErrNotStored] when the event was
// not stored, which the buffer counts as lost; [ErrDuplicate] for another
// event under a stored ID; ctx's error when ctx ended before the event
// joined a commit (afterwards ctx does not interrupt the commit); and, only
// at level Delivered, [ErrNotDelivered] for an event that is stored, together
// with [ErrRefused] or ctx's error when that is why.
func (b *Buffer) Write(ctx context.Context, e audit.Event) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("auditbuffer: write: %w", err)
	}
	if e.ID == "" {
		e.ID, _ = idGen.NewPrefixed(outbox.IDPrefix) // the prefix is a valid constant
	}
	req := newRequest()
	req.id, req.action = e.ID, e.Action
	req.reserved = b.reserved != nil && b.reserved(e)
	level := Stored
	if b.level != nil {
		level = b.level(e)
	}
	var err error
	if req.payload, err = json.Marshal(e); err != nil {
		b.mu.Lock()
		b.loseLocked(b.clk.Now())
		b.mu.Unlock()
		b.wake()
		return fmt.Errorf("%w: encode: %w", ErrNotStored, err)
	}

	var accepted chan error
	if level != Stored {
		// Registered before the commit, so no delivery can be missed.
		accepted = b.await(req.id)
		defer b.forget(req.id, accepted)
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
		b.mu.Lock()
		i := slices.Index(b.queue, req)
		leader := req.leader
		if !leader && i >= 0 {
			b.queue = slices.Delete(b.queue, i, i+1)
			b.mu.Unlock()
			return fmt.Errorf("auditbuffer: write: %w", ctx.Err())
		}
		b.mu.Unlock()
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

// commit writes the queued requests, the caller's first, in one transaction,
// then hands the lead to the first request that arrived since.
func (b *Buffer) commit(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	var (
		batch    []*request
		recorded gap // the losses the gap event of this commit records
	)
	take := func() {
		if batch != nil {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		n := min(len(b.queue), maxCommit)
		batch = slices.Clone(b.queue[:n])
		b.queue = slices.Delete(b.queue, 0, n)
	}
	err := b.db.Tx(ctx, "auditbuffer.write", func(tx *sqlitedb.Tx) error {
		take() // after the wait for the writer, so that more writes share it
		recorded = gap{}
		return b.store(ctx, tx, batch, &recorded)
	})
	take()
	if err != nil {
		cause := ErrNotStored
		if sqlitedb.IsFull(err) {
			cause = ErrFull
		}
		err = fmt.Errorf("%w: %w", cause, err)
	}

	b.mu.Lock()
	now, refused, stored := b.clk.Now(), false, false
	if err == nil && recorded.count > 0 {
		b.gap.count -= recorded.count
		b.gap.from = recorded.until // for the losses counted since
		b.refusing = false
	}
	for _, r := range batch {
		if err != nil {
			r.err, r.delivered = err, false
		}
		if r.payload == nil {
			continue
		}
		switch {
		case errors.Is(r.err, ErrFull), errors.Is(r.err, ErrNotStored):
			b.loseLocked(now)
			b.refusing = b.refusing || errors.Is(r.err, ErrFull)
			refused = true
		case r.err == nil:
			stored = true
			if !r.reserved {
				b.refusing = false
			}
		}
	}
	b.mu.Unlock()
	if stored || refused {
		b.wake()
	}

	for _, r := range batch {
		close(r.done)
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
func (b *Buffer) store(ctx context.Context, tx *sqlitedb.Tx, batch []*request, recorded *gap) error {
	if err := setPageLimit(ctx, tx, b.maxPages); err != nil {
		return err
	}
	// The connection is shared with delivery, whose updates free space and
	// must not hit the limit.
	defer func() { _ = setPageLimit(ctx, tx, maxPageCount) }()
	var used usage
	err := tx.QueryRowContext(ctx, b.sql("SELECT events, bytes FROM {t}_usage")).Scan(&used.events, &used.bytes)
	if err != nil {
		return fmt.Errorf("read usage: %w", err)
	}
	if err := b.storeGap(ctx, tx, &used, recorded); err != nil {
		return err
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
		case !bytes.Equal(stored, r.payload):
			r.err = fmt.Errorf("%w: %q", ErrDuplicate, r.id)
			continue
		default:
			r.delivered = published.Valid
			if dead.Valid {
				r.err = ErrRefused
			}
			continue
		}
		if !b.fits(used, int64(len(r.payload)), r.reserved) {
			r.err = fmt.Errorf("%w: %d events and %d bytes held", ErrFull, used.events, used.bytes)
			continue
		}
		if err := b.insert(ctx, tx, r.id, r.action, r.payload); err != nil {
			return err
		}
		used.events++
		used.bytes += int64(len(r.payload))
	}
	return nil
}

func (b *Buffer) insert(ctx context.Context, tx *sqlitedb.Tx, id, action string, payload []byte) error {
	_, err := outbox.Enqueue(ctx, timed{tx, b.clk.Now()},
		outbox.Message{ID: id, Subject: b.subject, Type: action, Payload: payload},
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
func (b *Buffer) storeGap(ctx context.Context, tx *sqlitedb.Tx, used *usage, recorded *gap) error {
	b.mu.Lock()
	lost := b.gap
	b.mu.Unlock()
	if lost.count == 0 {
		return nil
	}
	e := audit.Event{
		Time:    b.clk.Now().UTC(),
		Action:  ActionGap,
		Outcome: audit.OutcomeFailure,
		Reason:  "events_lost",
		Actor:   audit.Actor{Kind: audit.KindSystem, ID: "auditbuffer"},
		Details: map[string]any{
			"count": lost.count,
			"from":  lost.from.UTC().Format(time.RFC3339Nano),
			"until": lost.until.UTC().Format(time.RFC3339Nano),
		},
	}
	e.ID, _ = idGen.NewPrefixed(outbox.IDPrefix)
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode gap event: %w", err)
	}
	l := b.limits(false)
	if used.events > 0 && (used.events+1 >= l.events || int64(len(payload)) >= l.bytes-used.bytes) {
		return nil
	}
	if err := b.insert(ctx, tx, e.ID, e.Action, payload); err != nil {
		return err
	}
	used.events++
	used.bytes += int64(len(payload))
	*recorded = lost
	return nil
}

// loseLocked counts one refused event. b.mu is held.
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
	b.mu.Lock()
	pending := b.gap.count > 0
	b.mu.Unlock()
	if !pending {
		return
	}
	if err := b.submit(ctx, newRequest()); err != nil {
		b.log.Warn("auditbuffer: cannot write the gap event", "error", err)
	}
}
