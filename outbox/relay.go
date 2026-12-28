package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sqlitedb"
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
	// it. A non-nil error makes the relay retry later with backoff, unless
	// [backoff.IsPermanent] is true for it: mark an error that publishing the
	// same message again cannot fix (an invalid subject, a payload over the
	// limit) with [backoff.Permanent], and the relay dead-letters the message
	// at once. Leave every other error unmarked. A panic is recovered and
	// counted as a failure to retry. Publish must honor ctx: the
	// per-call timeout works only through it, so an implementation that
	// ignores ctx can block the relay indefinitely.
	Publish(ctx context.Context, m Message) error
}

// Relay publishes the rows [Enqueue] wrote. It reads due rows in creation
// order, hands them to a [Publisher], and records the outcome: published, to
// retry after a backoff, or dead-lettered once it failed MaxAttempts times,
// is older than MaxAge or failed with a [backoff.Permanent] error. Delivery is strictly in order: a failed row is
// retried after its backoff, and until then it holds back every row created
// after it (it stops holding them back once it is dead-lettered, by the relay
// or by hand with [Relay.GiveUp]).
//
// [Relay.Run] never polls: it sleeps until [Relay.Kick] or until the earliest
// retry falls due.
//
// A Relay is safe for concurrent use; its rounds are serialized, so [Relay.Once]
// called while [Relay.Run] is going waits for the running round. Run one
// Relay per outbox table: rows are not claimed or leased, so a second relay
// (another Relay value, or another process) reads the same pending rows and
// publishes them twice. Outcomes are only recorded on rows that are still
// pending, so such a duplicate never leaves a row both published and dead.
// [Relay.Kick], [Relay.Status], [Relay.ListDead], [Relay.Purge], [Relay.GiveUp]
// and the requeue methods may be called at any time.
type Relay struct {
	db        *sql.DB
	table     Table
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
	round     sync.Mutex // serializes rounds
	mu        sync.Mutex
	published int64
	failed    int64
	lastErr   string
	lastErrAt time.Time

	// See giveup.go. All guarded by mu, except fenced, guarded by round.
	sending     *string        // the ID being sent
	giving      map[string]int // GiveUp calls running, by ID
	gaveUp      chan struct{}  // closed and replaced when one returns
	giveUpCalls uint64
	fenced      uint64 // calls settled before the last fence

	beforeClaim func(id string) // test seam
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
// [DefaultTimeout]). It must be positive. The bound is a context deadline, so
// it only takes effect if the [Publisher] honors its context.
func WithTimeout(d time.Duration) RelayOption { return func(r *Relay) { r.timeout = d } }

// WithRelayTable sets the outbox table the relay reads and updates (default
// [DefaultTable]). An invalid name makes [NewRelay] return [ErrInvalidOption].
// Give [Enqueue] the same name with [WithTable].
func WithRelayTable(name string) RelayOption { return func(r *Relay) { r.table = Table(name) } }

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

// NewRelay returns a relay that publishes the outbox table of db ([DefaultTable]
// unless [WithRelayTable] says otherwise) through pub. Defaults: [WithPolicy] one second doubling to five minutes with
// symmetric jitter 0.5, [DefaultMaxAttempts], [DefaultMaxAge],
// [DefaultBatch], [DefaultTimeout], the system clock and no logging. It
// returns an error wrapping [ErrInvalidOption] when db or pub is nil or an
// option is out of range. For sqlitedb pass the writer, DB.Write().
func NewRelay(db *sql.DB, pub Publisher, opts ...RelayOption) (*Relay, error) {
	r := &Relay{
		db:       db,
		table:    DefaultTable,
		pub:      pub,
		policy:   backoff.Policy{Base: time.Second, Max: 5 * time.Minute, Jitter: 0.5, JitterMode: backoff.JitterSymmetric},
		maxTries: DefaultMaxAttempts,
		maxAge:   DefaultMaxAge,
		batch:    DefaultBatch,
		timeout:  DefaultTimeout,
		kick:     make(chan struct{}, 1),
		giving:   map[string]int{},
		gaveUp:   make(chan struct{}),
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
	case r.table.check() != nil:
		return nil, fmt.Errorf("%w: table name %q is not a plain identifier", ErrInvalidOption, string(r.table))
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

// Run publishes due rows until ctx ends, and returns an error wrapping ctx's.
// It first drains what is due, then sleeps on [Relay.Kick] and one timer set
// to the earliest pending retry (never longer than an hour); it does not
// poll. After a failed publish it sleeps until that message's retry is due,
// so a destination that is down is tried once per backoff, not once per
// pending row. A database error is logged and retried after the policy's
// delay.
//
// Each wake-up arms a new timer on the clock; the previous one is abandoned,
// so a [clock.Fake] counts one more waiter per kick.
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
		res, err := r.once(ctx)
		if ctx.Err() != nil {
			return 0
		}
		if err != nil {
			*errs++
			r.log.Warn("outbox: relay round failed", slog.Any("error", err))
			return r.policy.Delay(*errs, r.rnd)
		}
		*errs = 0
		if !res.retryAt.IsZero() {
			// The head of the queue is backing off; nothing behind it is due.
			return min(max(res.retryAt.Sub(r.clk.Now()), 0), idle)
		}
		if res.failed == 0 && res.published+res.skipped < r.batch {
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

// untilNext returns how long until the oldest pending row is due. Rows
// behind it wait for it, so its time is the time of the next round.
func (r *Relay) untilNext(ctx context.Context) (time.Duration, error) {
	var next int64
	err := r.db.QueryRowContext(ctx, r.table.sql(`SELECT next_attempt_at FROM {t}
WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at, rowid LIMIT 1`)).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return idle, nil
	}
	if err != nil {
		return 0, fmt.Errorf("outbox: read next attempt: %w", err)
	}
	return min(max(sqlitedb.FromMillis(next).Sub(r.clk.Now()), 0), idle), nil
}

type row struct {
	msg      Message
	created  time.Time
	attempts int
}

// badRow is a pending row that cannot be published as stored.
type badRow struct {
	id  string
	err error
}

// roundResult is the outcome of one round.
type roundResult struct {
	published, failed int
	// skipped counts rows of the batch that were no longer pending.
	skipped int
	// retryAt is when the row that failed is tried again; zero when no row
	// failed or the failed row was dead-lettered.
	retryAt time.Time
}

// Once publishes one batch of due messages in creation order and returns how
// many were published and how many failed. Delivery is strictly in order: a
// row that is not yet due (it is backing off) holds back every row created
// after it, and the first failure ends the round (failed is then 1), because
// the destination is probably unreachable. The failed row is rescheduled
// with the policy's backoff, or dead-lettered when it reached the attempt
// limit or the age limit, or at once when the error is permanent
// ([backoff.IsPermanent]); a dead-lettered row no longer holds anything back.
// A row whose stored headers cannot be decoded is dead-lettered without
// being published and counts as failed. A row that stopped being pending
// after the batch was read, as one given up with [Relay.GiveUp], is skipped
// and counts as neither.
//
// Once returns the database error, or an error wrapping ctx's if ctx ends
// during a publish (the row is then left untouched). A message that was
// published is recorded even when ctx ends right after. Rounds of one Relay
// are serialized: a Once call waits for a running round (including one of
// [Relay.Run]) to finish.
func (r *Relay) Once(ctx context.Context) (published, failed int, err error) {
	res, err := r.once(ctx)
	return res.published, res.failed, err
}

func (r *Relay) once(ctx context.Context) (res roundResult, err error) {
	r.round.Lock()
	defer r.round.Unlock()
	gave, err := r.fence(ctx)
	if err != nil {
		return res, err
	}
	rows, bad, err := r.due(ctx, r.clk.Now())
	if err != nil {
		return res, err
	}
	for _, b := range bad {
		marked, err := r.markDead(ctx, b.id, fmt.Sprintf("undecodable headers: %v", b.err))
		if err != nil {
			res.failed++
			return res, err
		}
		if marked {
			res.failed++
		} else {
			res.skipped++
		}
	}
	for _, rw := range rows {
		if r.beforeClaim != nil {
			r.beforeClaim(rw.msg.ID)
		}
		pending, err := r.claim(ctx, rw.msg.ID, gave)
		if err != nil {
			return res, err
		}
		if !pending {
			res.skipped++
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, r.timeout)
		perr := r.publish(pctx, rw.msg)
		cancel()
		if perr == nil {
			// The mark of claim stays until the outcome is recorded.
			if err := r.markPublished(ctx, rw.msg.ID); err != nil {
				return res, err
			}
			r.sent()
			res.published++
			r.note(nil)
			if ctx.Err() != nil {
				return res, fmt.Errorf("outbox: publish interrupted: %w", ctx.Err())
			}
			continue
		}
		if ctx.Err() != nil {
			r.sent()
			return res, fmt.Errorf("outbox: publish interrupted: %w", ctx.Err())
		}
		res.failed++
		retryAt, err := r.markFailed(ctx, rw, perr)
		if err != nil {
			return res, err
		}
		r.sent()
		res.retryAt = retryAt
		r.note(perr)
		break
	}
	return res, nil
}

func (r *Relay) publish(ctx context.Context, m Message) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: %v", errPublisherPanic, p)
		}
	}()
	return r.pub.Publish(ctx, m)
}

// due reads up to a batch of the oldest pending rows and returns those that
// are due, stopping at the first one that is not. Rows with undecodable
// headers are returned separately.
func (r *Relay) due(ctx context.Context, now time.Time) (rows []row, bad []badRow, err error) {
	rs, err := r.db.QueryContext(ctx, r.table.sql(`SELECT id, subject, type, headers, payload, created_at, attempts, next_attempt_at FROM {t}
WHERE published_at IS NULL AND dead_at IS NULL
ORDER BY created_at, rowid LIMIT ?`), r.batch)
	if err != nil {
		return nil, nil, fmt.Errorf("outbox: read due rows: %w", err)
	}
	defer func() { _ = rs.Close() }() // a read-only result set; Err below reports failures
	for rs.Next() {
		var (
			rw      row
			headers string
			created int64
			next    int64
		)
		if err := rs.Scan(&rw.msg.ID, &rw.msg.Subject, &rw.msg.Type, &headers, &rw.msg.Payload, &created, &rw.attempts, &next); err != nil {
			return nil, nil, fmt.Errorf("outbox: scan row: %w", err)
		}
		if next > sqlitedb.Millis(now) {
			break
		}
		if headers != "" && headers != "{}" {
			if err := json.Unmarshal([]byte(headers), &rw.msg.Headers); err != nil {
				bad = append(bad, badRow{id: rw.msg.ID, err: err})
				continue
			}
		}
		rw.created = sqlitedb.FromMillis(created)
		rows = append(rows, rw)
	}
	if err := rs.Err(); err != nil {
		return nil, nil, fmt.Errorf("outbox: read due rows: %w", err)
	}
	return rows, bad, nil
}

// The mark functions ignore cancellation of ctx: a message that was
// delivered must be recorded as such. They only touch rows that are still
// pending, so a second relay cannot undo the other's outcome.
func (r *Relay) markPublished(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(context.WithoutCancel(ctx), r.table.sql(`UPDATE {t} SET published_at = ?, last_error = '' WHERE id = ? AND published_at IS NULL AND dead_at IS NULL`),
		sqlitedb.Millis(r.clk.Now()), id)
	if err != nil {
		return fmt.Errorf("outbox: mark %s published: %w", id, err)
	}
	return nil
}

// markDead reports whether it dead-lettered the row, which it does not when
// the row is no longer pending.
func (r *Relay) markDead(ctx context.Context, id, msg string) (bool, error) {
	r.log.Error("outbox: message dead-lettered", slog.String("id", id), slog.String("error", msg))
	res, err := r.db.ExecContext(context.WithoutCancel(ctx), r.table.sql(`UPDATE {t} SET last_error = ?, dead_at = ? WHERE id = ? AND published_at IS NULL AND dead_at IS NULL`),
		msg, sqlitedb.Millis(r.clk.Now()), id)
	if err != nil {
		return false, wrapMark(id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrapMark(id, err)
}

// markFailed records a failed attempt using the time it failed at, and
// returns when the row is tried again (zero when it was dead-lettered).
func (r *Relay) markFailed(ctx context.Context, rw row, perr error) (time.Time, error) {
	now := r.clk.Now()
	attempts := rw.attempts + 1
	msg := truncate(perr.Error(), 500)
	ctx = context.WithoutCancel(ctx)
	if backoff.IsPermanent(perr) || attempts >= r.maxTries || now.Sub(rw.created) >= r.maxAge {
		r.log.Error("outbox: message dead-lettered", slog.String("id", rw.msg.ID), slog.String("subject", rw.msg.Subject),
			slog.Int("attempts", attempts), slog.String("error", msg))
		_, err := r.db.ExecContext(ctx, r.table.sql(`UPDATE {t} SET attempts = ?, last_error = ?, dead_at = ?
WHERE id = ? AND published_at IS NULL AND dead_at IS NULL`), attempts, msg, sqlitedb.Millis(now), rw.msg.ID)
		return time.Time{}, wrapMark(rw.msg.ID, err)
	}
	r.log.Warn("outbox: publish failed, will retry", slog.String("id", rw.msg.ID), slog.String("subject", rw.msg.Subject),
		slog.Int("attempts", attempts), slog.String("error", msg))
	next := now.Add(r.policy.Delay(attempts, r.rnd))
	_, err := r.db.ExecContext(ctx, r.table.sql(`UPDATE {t} SET attempts = ?, last_error = ?, next_attempt_at = ?
WHERE id = ? AND published_at IS NULL AND dead_at IS NULL`), attempts, msg, sqlitedb.Millis(next), rw.msg.ID)
	return next, wrapMark(rw.msg.ID, err)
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

// truncate cuts s to at most n bytes without splitting a UTF-8 character and
// replaces invalid UTF-8 with U+FFFD.
func truncate(s string, n int) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
