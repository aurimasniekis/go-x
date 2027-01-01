package auditbuffer

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Level is how far an event must get before [Buffer.Write] returns nil.
type Level uint8

// Levels of [WithLevel].
const (
	// Stored means committed to the local database and synced to disk.
	Stored Level = iota
	// Delivered means stored, and accepted by the destination within the
	// wait limit of [WithDeliveryWait].
	Delivered
)

// Defaults of a [Buffer] built without the matching option.
const (
	// DefaultMaxEvents is the most undelivered events the buffer holds.
	DefaultMaxEvents int64 = 100_000
	// DefaultMaxBytes is the most encoded event bytes the buffer holds.
	DefaultMaxBytes int64 = 256 << 20
	// DefaultReservePercent is the share of both limits kept for the events
	// [WithReserved] selects.
	DefaultReservePercent = 10
	// DefaultDeliveryWait is how long a [Delivered] write waits.
	DefaultDeliveryWait = 5 * time.Second
	// DefaultSubject is the outbox subject of every buffered event.
	DefaultSubject = "audit.events"
	// DefaultTable is the name of the table of buffered events.
	DefaultTable = string(outbox.DefaultTable)
)

// ActionGap is the action of the event the buffer writes after it lost
// events. Its actor is the system "auditbuffer", its outcome is failure and
// its details are "count" (events refused), "from" and "until" (RFC 3339
// times of the first and the last refusal).
const ActionGap = "audit.buffer.gap"

// DefaultPolicy returns the delay schedule between failed deliveries used
// without [WithPolicy]: one second doubling to thirty seconds, with
// symmetric jitter of 0.5.
func DefaultPolicy() backoff.Policy {
	return backoff.Policy{Base: time.Second, Max: 30 * time.Second, Jitter: 0.5, JitterMode: backoff.JitterSymmetric}
}

// Buffer is an [audit.Sink] that stores first and delivers later. Create it
// with [New] and start [Buffer.Run] to deliver; the zero value is not usable.
//
// A Buffer has nothing to close. Cancel the context of Run and wait for it
// to return, let the last Write return, then close the database. Events that
// were not delivered stay in it and are sent by the next Buffer. The count of
// lost events that no gap event has recorded yet is kept in memory only.
//
// A Buffer is safe for concurrent use. Use one Buffer, in one process, for
// one database: a second one would send every event too.
type Buffer struct {
	db    *sqlitedb.DB
	to    outbox.Publisher
	relay *outbox.Relay
	table string

	maxEvents, maxBytes int64
	reserve             int
	reserved            func(audit.Event) bool
	level               func(audit.Event) Level
	wait                time.Duration
	observer            func(Status)
	subject             string
	policy              backoff.Policy
	clk                 clock.Clock
	log                 *slog.Logger

	maxPages int64 // backstop against a wrong count
	kick     chan struct{}

	mu            sync.Mutex
	queue         []*request // writes waiting for the next commit
	leading       bool
	waiters       map[string][]chan error // Delivered writes, by event ID
	lost          uint64
	gap           gap // losses no gap event records yet
	refusing      bool
	delivered     uint64
	lastDelivered time.Time
	lastError     string
}

// Option configures a [Buffer].
type Option func(*Buffer) error

// WithMaxEvents sets the most undelivered events, dead ones included
// (default [DefaultMaxEvents]). It must be positive.
func WithMaxEvents(n int64) Option {
	return func(b *Buffer) error {
		if n <= 0 {
			return fmt.Errorf("%w: max events %d", ErrInvalidOption, n)
		}
		b.maxEvents = n
		return nil
	}
}

// WithMaxBytes sets the most encoded bytes of undelivered events, dead ones
// included (default [DefaultMaxBytes]). The database file is larger: it also
// holds rows' other columns and indexes. It must be positive.
func WithMaxBytes(n int64) Option {
	return func(b *Buffer) error {
		if n <= 0 {
			return fmt.Errorf("%w: max bytes %d", ErrInvalidOption, n)
		}
		b.maxBytes = n
		return nil
	}
}

// WithReserve sets the share of both limits, in percent from 0 to 100, that
// only events selected by [WithReserved] may use (default
// [DefaultReservePercent]). Without WithReserved that share stays unused.
func WithReserve(percent int) Option {
	return func(b *Buffer) error {
		if percent < 0 || percent > 100 {
			return fmt.Errorf("%w: reserve %d percent", ErrInvalidOption, percent)
		}
		b.reserve = percent
		return nil
	}
}

// WithReserved selects the events that may use the reserve, such as
// credential use and administrative changes. The default selects none. fn
// runs on the writing goroutine and must be safe for concurrent use; nil
// keeps the default.
func WithReserved(fn func(audit.Event) bool) Option {
	return func(b *Buffer) error {
		b.reserved = fn
		return nil
	}
}

// WithLevel chooses how far each event must get before [Buffer.Write]
// returns nil. The default is [Stored] for every event. Any value other than
// Stored means [Delivered]. fn runs on the writing goroutine and must be safe
// for concurrent use; nil keeps the default.
func WithLevel(fn func(audit.Event) Level) Option {
	return func(b *Buffer) error {
		b.level = fn
		return nil
	}
}

// WithDeliveryWait sets how long a [Delivered] write waits for the
// destination after the event is stored (default [DefaultDeliveryWait]). It
// must be positive.
func WithDeliveryWait(d time.Duration) Option {
	return func(b *Buffer) error {
		if d <= 0 {
			return fmt.Errorf("%w: delivery wait %v", ErrInvalidOption, d)
		}
		b.wait = d
		return nil
	}
}

// WithObserver sets a function that [Buffer.Run] calls with the [Status]
// after every delivery round, for metrics and alerts. A refused write wakes
// Run, so a full buffer is reported without waiting for a retry. fn runs on
// Run's goroutine and delays delivery while it runs; nil means none, the
// default.
func WithObserver(fn func(Status)) Option {
	return func(b *Buffer) error {
		b.observer = fn
		return nil
	}
}

// WithSubject sets the outbox subject of the events (default
// [DefaultSubject]), for a publisher that routes by it. It must not be empty.
func WithSubject(subject string) Option {
	return func(b *Buffer) error {
		if subject == "" {
			return fmt.Errorf("%w: empty subject", ErrInvalidOption)
		}
		b.subject = subject
		return nil
	}
}

// WithTable sets the name of the table of events (default [DefaultTable]).
// The table of counts is named after it with the suffix "_usage". It must be
// a plain SQL identifier.
func WithTable(name string) Option {
	return func(b *Buffer) error {
		if _, err := outbox.SchemaFor(name); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidOption, err)
		}
		b.table = name
		return nil
	}
}

// WithPolicy sets the delay schedule between failed deliveries (default
// [DefaultPolicy]). Delivery is retried without an end whatever the policy.
func WithPolicy(p backoff.Policy) Option {
	return func(b *Buffer) error {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidOption, err)
		}
		b.policy = p
		return nil
	}
}

// WithClock sets the clock that stamps rows and gap events and provides the
// retry and delivery-wait timers (default [clock.System]). A nil c is
// ignored.
func WithClock(c clock.Clock) Option {
	return func(b *Buffer) error {
		if c != nil {
			b.clk = c
		}
		return nil
	}
}

// WithLogger sets the logger for failed and refused deliveries. It gets the
// destination's error texts. By default the buffer logs nothing. A nil l is
// ignored.
func WithLogger(l *slog.Logger) Option {
	return func(b *Buffer) error {
		if l != nil {
			b.log = l
		}
		return nil
	}
}

// New returns a Buffer that stores events in db and delivers them to "to",
// which is [To] of a sink or any other [outbox.Publisher]. The publisher gets
// the event ID as the message ID, the action as its type and the event's
// JSON form as payload; it must treat an ID it already has as accepted, and
// mark an error that retrying cannot fix with [backoff.Permanent].
//
// db needs to be a database of the buffer's own, opened with
// sqlitedb.WithSynchronous(sqlitedb.SynchronousFull): New returns an error
// wrapping [ErrNotDurable] for a weaker setting. New creates the tables (see
// [Schema]), checks the whole database with PRAGMA quick_check and makes
// every pending event due. It returns an error wrapping [ErrInvalidOption]
// for a nil db or publisher or a bad option,
// [sqlitedb.ErrSchemaMismatch] when a table of that name has other columns,
// and the database error, such as one wrapping [sqlitedb.ErrCorrupt],
// otherwise. It never deletes or replaces a database it cannot read.
func New(ctx context.Context, db *sqlitedb.DB, to outbox.Publisher, opts ...Option) (*Buffer, error) {
	b := &Buffer{
		db:        db,
		to:        to,
		table:     DefaultTable,
		maxEvents: DefaultMaxEvents,
		maxBytes:  DefaultMaxBytes,
		reserve:   DefaultReservePercent,
		wait:      DefaultDeliveryWait,
		subject:   DefaultSubject,
		policy:    DefaultPolicy(),
		clk:       clock.System(),
		log:       slog.New(slog.DiscardHandler),
		kick:      make(chan struct{}, 1),
		waiters:   map[string][]chan error{},
	}
	for _, o := range opts {
		if o != nil {
			if err := o(b); err != nil {
				return nil, err
			}
		}
	}
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	if to == nil {
		return nil, fmt.Errorf("%w: nil destination", ErrInvalidOption)
	}
	if err := b.open(ctx); err != nil {
		return nil, err
	}
	relay, err := outbox.NewRelay(db.Write(), publisher{b},
		outbox.WithRelayTable(b.table),
		outbox.WithClock(b.clk),
		outbox.WithPolicy(b.policy),
		outbox.WithMaxAttempts(math.MaxInt),
		outbox.WithMaxAge(math.MaxInt64),
		outbox.WithLogger(b.log))
	if err != nil {
		return nil, fmt.Errorf("auditbuffer: %w", err)
	}
	b.relay = relay
	return b, nil
}
