package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
)

// Defaults of a [Relay] built without the matching option.
const (
	// DefaultMaxAttempts is the number of failed publish attempts after
	// which a message is dead-lettered.
	DefaultMaxAttempts = 50
	// DefaultMaxAge is the age after which a message that fails to publish
	// is dead-lettered.
	DefaultMaxAge = 24 * time.Hour
	// DefaultBatch is the most messages one [Relay.Once] round publishes.
	DefaultBatch = 100
	// DefaultTimeout bounds one [Publisher.Publish] call.
	DefaultTimeout = 10 * time.Second
	// recentFailures is how many failed messages [Status] lists.
	recentFailures = 10
)

// ErrInvalidOption is returned, wrapped, by [NewRelay] for a nil database
// or publisher, or an option value out of range.
var ErrInvalidOption = errors.New("outbox: invalid option")

var errPublisherPanic = errors.New("outbox: publisher panicked")

// Publisher sends a message to its destination. Delivery is at least once:
// the same message (same ID) can be published again after a crash or a lost
// acknowledgement, so implementations pass ID on as a deduplication key.
type Publisher interface {
	// Publish sends m and returns nil only once the destination has accepted
	// it. A non-nil error makes the relay retry later with backoff. A panic
	// is recovered and counted as a failure.
	Publish(ctx context.Context, m Message) error
}

// Relay publishes the rows [Enqueue] wrote. It reads due rows in creation
// order, hands them to a [Publisher], and records the outcome: published, to
// retry after a backoff, or dead-lettered once it failed MaxAttempts times
// or is older than MaxAge. A failed publish ends the round, so the rows
// behind it are not published ahead of it.
//
// [Relay.Run] never polls: it sleeps until [Relay.Kick] or until the earliest
// retry falls due.
//
// A Relay is safe for concurrent use, except that rounds must not overlap:
// run one [Relay.Run] (or call [Relay.Once] from one goroutine at a time) per
// outbox table. Rows are not claimed or leased, so a second relay, or an
// overlapping round, reads the same pending rows and publishes them twice.
// [Relay.Kick], [Relay.Status], [Relay.Purge] and the requeue methods may be
// called at any time.
type Relay struct {
	db        *sql.DB
	pub       Publisher
	policy    backoff.Policy
	rnd       func() float64
	maxTries  int
	maxAge    time.Duration
	batch     int
	timeout   time.Duration
	clk       clock.Clock
	log       *slog.Logger
	kick      chan struct{}
	mu        sync.Mutex
	published int64
	failed    int64
	lastErr   string
	lastErrAt time.Time
}

// RelayOption configures a [Relay]. See [NewRelay] for the defaults.
type RelayOption func(*Relay)

// WithPolicy sets the retry delay schedule. The default is one second doubling
// to five minutes, with symmetric jitter of 0.5. An invalid policy makes
// [NewRelay] return [ErrInvalidOption].
func WithPolicy(p backoff.Policy) RelayOption { return func(r *Relay) { r.policy = p } }

// WithMaxAttempts sets how many failed publish attempts dead-letter a
// message (default [DefaultMaxAttempts]). It must be positive.
func WithMaxAttempts(n int) RelayOption { return func(r *Relay) { r.maxTries = n } }

// WithMaxAge sets the age (since enqueue) at which a failing message is
// dead-lettered (default [DefaultMaxAge]). It must be positive.
func WithMaxAge(d time.Duration) RelayOption { return func(r *Relay) { r.maxAge = d } }

// WithBatch sets how many messages one round reads (default [DefaultBatch]).
// It must be positive.
func WithBatch(n int) RelayOption { return func(r *Relay) { r.batch = n } }

// WithTimeout bounds each [Publisher.Publish] call (default
// [DefaultTimeout]). It must be positive.
func WithTimeout(d time.Duration) RelayOption { return func(r *Relay) { r.timeout = d } }

// WithClock sets the clock that decides which rows are due, stamps retries
// and ages, and provides the timer [Relay.Run] sleeps on (default
// [clock.System]). A nil clock is ignored.
func WithClock(c clock.Clock) RelayOption { return func(r *Relay) { r.clk = c } }

// WithLogger sets the logger for dead-letters and failures. By default the
// relay logs nothing. A nil logger is ignored.
func WithLogger(l *slog.Logger) RelayOption { return func(r *Relay) { r.log = l } }

// WithRand sets the source of jitter, returning numbers in [0, 1) (default
// math/rand/v2). Tests pass a fixed function for deterministic delays.
func WithRand(rnd func() float64) RelayOption { return func(r *Relay) { r.rnd = rnd } }

// NewRelay returns a relay that publishes the outbox table of db through
// pub. Defaults: [WithPolicy] one second doubling to five minutes with
// symmetric jitter 0.5, [DefaultMaxAttempts], [DefaultMaxAge],
// [DefaultBatch], [DefaultTimeout], the system clock and no logging. It
// returns an error wrapping [ErrInvalidOption] when db or pub is nil or an
// option is out of range. For sqlitedb pass the writer, DB.Write().
func NewRelay(db *sql.DB, pub Publisher, opts ...RelayOption) (*Relay, error) {
	r := &Relay{
		db:       db,
		pub:      pub,
		policy:   backoff.Policy{Base: time.Second, Max: 5 * time.Minute, Jitter: 0.5, JitterMode: backoff.JitterSymmetric},
		maxTries: DefaultMaxAttempts,
		maxAge:   DefaultMaxAge,
		batch:    DefaultBatch,
		timeout:  DefaultTimeout,
		kick:     make(chan struct{}, 1),
	}
	for _, o := range opts {
		if o != nil {
			o(r)
		}
	}
	switch {
	case db == nil:
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	case pub == nil:
		return nil, fmt.Errorf("%w: nil publisher", ErrInvalidOption)
	case r.maxTries <= 0:
		return nil, fmt.Errorf("%w: max attempts %d", ErrInvalidOption, r.maxTries)
	case r.maxAge <= 0:
		return nil, fmt.Errorf("%w: max age %v", ErrInvalidOption, r.maxAge)
	case r.batch <= 0:
		return nil, fmt.Errorf("%w: batch %d", ErrInvalidOption, r.batch)
	case r.timeout <= 0:
		return nil, fmt.Errorf("%w: timeout %v", ErrInvalidOption, r.timeout)
	}
	if err := r.policy.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	if r.clk == nil {
		r.clk = clock.System()
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	return r, nil
}

// Kick wakes [Relay.Run] to publish due rows now. It never blocks, repeated
// kicks before the relay wakes coalesce into one, and it is safe on a nil
// Relay. Call it after the transaction that enqueued has committed (or use
// [WithRelay]).
func (r *Relay) Kick() {
	if r == nil {
		return
	}
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run publishes due rows until ctx ends, and returns an error wrapping ctx's. It first
// drains what is due, then sleeps on [Relay.Kick] and one timer set to the
// earliest pending retry (never longer than an hour); it does not poll.
// A database error is logged and retried after the policy's delay.
func (r *Relay) Run(ctx context.Context) error {
	errs := 0
	for {
		wait := r.drain(ctx, &errs)
		select {
		case <-ctx.Done():
			return fmt.Errorf("outbox: relay stopped: %w", ctx.Err())
		case <-r.kick:
		case <-r.clk.After(wait):
		}
	}
}

// drain publishes rounds until nothing is due and returns how long to sleep.
func (r *Relay) drain(ctx context.Context, errs *int) time.Duration {
	for {
		n, failed, err := r.Once(ctx)
		if ctx.Err() != nil {
			return 0
		}
		if err != nil {
			*errs++
			r.log.Warn("outbox: relay round failed", slog.Any("error", err))
			return r.policy.Delay(*errs, r.rnd)
		}
		*errs = 0
		if failed > 0 || n < r.batch {
			break
		}
	}
	d, err := r.untilNext(ctx)
	if err != nil {
		*errs++
		r.log.Warn("outbox: cannot read next attempt", slog.Any("error", err))
		return r.policy.Delay(*errs, r.rnd)
	}
	return d
}

// idle is the longest sleep when nothing is pending; a kick ends it early.
const idle = time.Hour

func (r *Relay) untilNext(ctx context.Context) (time.Duration, error) {
	var next sql.NullInt64
	err := r.db.QueryRowContext(ctx, `SELECT MIN(next_attempt_at) FROM outbox
WHERE published_at IS NULL AND dead_at IS NULL`).Scan(&next)
	if err != nil {
		return 0, fmt.Errorf("outbox: read next attempt: %w", err)
	}
	if !next.Valid {
		return idle, nil
	}
	return min(max(time.UnixMicro(next.Int64).Sub(r.clk.Now()), 0), idle), nil
}

type row struct {
	msg      Message
	created  time.Time
	attempts int
}

// Once publishes one batch of due messages in creation order and returns how
// many were published and how many failed. The first failure ends the round
// (failed is then 1): the destination is probably unreachable, and later rows
// must not overtake the failed one. The failed row is rescheduled with the
// policy's backoff, or dead-lettered when it reached the attempt limit or
// the age limit. Once returns the database error, or an error wrapping ctx's if ctx ends
// during a publish (the row is then left untouched).
func (r *Relay) Once(ctx context.Context) (published, failed int, err error) {
	now := r.clk.Now()
	rows, err := r.due(ctx, now)
	if err != nil {
		return 0, 0, err
	}
	for _, rw := range rows {
		pctx, cancel := context.WithTimeout(ctx, r.timeout)
		perr := r.publish(pctx, rw.msg)
		cancel()
		if ctx.Err() != nil {
			return published, failed, fmt.Errorf("outbox: publish interrupted: %w", ctx.Err())
		}
		if perr == nil {
			if err := r.markPublished(ctx, rw.msg.ID); err != nil {
				return published, failed, err
			}
			published++
			r.note(nil)
			continue
		}
		failed++
		if err := r.markFailed(ctx, rw, perr, now); err != nil {
			return published, failed, err
		}
		r.note(perr)
		break
	}
	return published, failed, nil
}

func (r *Relay) publish(ctx context.Context, m Message) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: %v", errPublisherPanic, p)
		}
	}()
	return r.pub.Publish(ctx, m)
}

func (r *Relay) due(ctx context.Context, now time.Time) ([]row, error) {
	rs, err := r.db.QueryContext(ctx, `SELECT id, subject, type, headers, payload, created_at, attempts FROM outbox
WHERE published_at IS NULL AND dead_at IS NULL AND next_attempt_at <= ?
ORDER BY created_at, rowid LIMIT ?`, now.UnixMicro(), r.batch)
	if err != nil {
		return nil, fmt.Errorf("outbox: read due rows: %w", err)
	}
	defer func() { _ = rs.Close() }() // a read-only result set; Err below reports failures
	var out []row
	for rs.Next() {
		var (
			rw      row
			headers string
			created int64
		)
		if err := rs.Scan(&rw.msg.ID, &rw.msg.Subject, &rw.msg.Type, &headers, &rw.msg.Payload, &created, &rw.attempts); err != nil {
			return nil, fmt.Errorf("outbox: scan row: %w", err)
		}
		if headers != "" && headers != "{}" {
			if err := json.Unmarshal([]byte(headers), &rw.msg.Headers); err != nil {
				return nil, fmt.Errorf("outbox: decode headers of %s: %w", rw.msg.ID, err)
			}
		}
		rw.created = time.UnixMicro(created).UTC()
		out = append(out, rw)
	}
	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("outbox: read due rows: %w", err)
	}
	return out, nil
}

// The mark functions ignore cancellation of ctx: a message that was
// delivered must be recorded as such.
func (r *Relay) markPublished(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(context.WithoutCancel(ctx),
		`UPDATE outbox SET published_at = ?, last_error = '' WHERE id = ? AND published_at IS NULL`,
		r.clk.Now().UnixMicro(), id)
	if err != nil {
		return fmt.Errorf("outbox: mark %s published: %w", id, err)
	}
	return nil
}

func (r *Relay) markFailed(ctx context.Context, rw row, perr error, now time.Time) error {
	attempts := rw.attempts + 1
	msg := truncate(perr.Error(), 500)
	ctx = context.WithoutCancel(ctx)
	dead := attempts >= r.maxTries || now.Sub(rw.created) >= r.maxAge
	if dead {
		r.log.Error("outbox: message dead-lettered", slog.String("id", rw.msg.ID), slog.String("subject", rw.msg.Subject),
			slog.Int("attempts", attempts), slog.String("error", msg))
		_, err := r.db.ExecContext(ctx, `UPDATE outbox SET attempts = ?, last_error = ?, dead_at = ? WHERE id = ?`,
			attempts, msg, now.UnixMicro(), rw.msg.ID)
		return wrapMark(rw.msg.ID, err)
	}
	r.log.Warn("outbox: publish failed, will retry", slog.String("id", rw.msg.ID), slog.String("subject", rw.msg.Subject),
		slog.Int("attempts", attempts), slog.String("error", msg))
	next := now.Add(r.policy.Delay(attempts, r.rnd))
	_, err := r.db.ExecContext(ctx, `UPDATE outbox SET attempts = ?, last_error = ?, next_attempt_at = ? WHERE id = ?`,
		attempts, msg, next.UnixMicro(), rw.msg.ID)
	return wrapMark(rw.msg.ID, err)
}

func wrapMark(id string, err error) error {
	if err != nil {
		return fmt.Errorf("outbox: record outcome of %s: %w", id, err)
	}
	return nil
}

func (r *Relay) note(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		r.published++
		return
	}
	r.failed++
	r.lastErr, r.lastErrAt = truncate(err.Error(), 500), r.clk.Now()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
