package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

// ErrInvalid is returned, wrapped, by [Enqueue] for a message or querier that
// cannot be stored (no querier, or an empty subject) and by the table
// functions for a table name that is not a plain SQL identifier.
var ErrInvalid = errors.New("outbox: invalid message")

// ErrDuplicate is returned, wrapped, by [Enqueue] when a message with the
// same ID is already in the outbox. Nothing is written in that case.
var ErrDuplicate = errors.New("outbox: duplicate message id")

// Querier is the part of *sql.DB, *sql.Tx, *sql.Conn and sqlitedb.Tx that the
// outbox uses. Pass the caller's transaction to [Enqueue] so the message
// commits or rolls back with the business change.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Message is one message to publish.
type Message struct {
	// ID identifies the message and is the deduplication key a [Publisher]
	// should pass on (for example as a broker message ID): the relay may
	// publish a message more than once. When it is empty Enqueue generates
	// "evt_" and a lowercase ULID (see [IDPrefix]), so generated IDs sort by
	// creation time; [WithIDFunc] replaces the generator.
	ID string
	// Subject is where the message goes (a topic or routing key). Required.
	Subject string
	// Type is an optional application-defined message type.
	Type string
	// Headers are optional string metadata, stored as JSON.
	Headers map[string]string
	// Payload is the message body; it is stored and published unchanged.
	Payload []byte
}

// EnqueueOption configures [Enqueue].
type EnqueueOption func(*enqueueConfig)

type enqueueConfig struct {
	relay *Relay
	table Table
	newID func() string
}

// IDPrefix is the prefix of the IDs [Enqueue] generates: "evt_" followed by
// a lowercase ULID, for example "evt_01hf7yat0004hmasw9nf6yy093".
const IDPrefix = "evt"

// idGen is shared by every Enqueue, so IDs made in one millisecond still
// sort in creation order.
var idGen = ulid.NewGenerator() //nolint:gochecknoglobals // shared monotonic generator

func newID() string {
	id, _ := idGen.NewPrefixed(IDPrefix) // the prefix is a valid constant
	return id
}

// WithTable makes [Enqueue] write to the table named name instead of
// [DefaultTable]. An invalid name makes Enqueue return an error wrapping
// [ErrInvalid]. Give the [Relay] the same name with [WithRelayTable].
func WithTable(name string) EnqueueOption {
	return func(c *enqueueConfig) { c.table = Table(name) }
}

// WithIDFunc sets the function that makes the ID of a message whose ID is
// empty, instead of "evt_" and a ULID. A nil function is ignored.
func WithIDFunc(fn func() string) EnqueueOption {
	return func(c *enqueueConfig) {
		if fn != nil {
			c.newID = fn
		}
	}
}

// WithRelay makes [Enqueue] wake r after the transaction commits, so the
// message is published without waiting for a timer. It works when the
// querier has an AfterCommit(func()) method, as sqlitedb.Tx does; the hook
// never runs on rollback. With any other querier nothing is registered and
// the caller calls [Relay.Kick] after its own commit.
func WithRelay(r *Relay) EnqueueOption {
	return func(c *enqueueConfig) { c.relay = r }
}

// Enqueue records m through q and returns its ID. q should be the caller's
// open transaction: the row then exists only if that transaction commits,
// and nothing is sent from inside it. Enqueue does no network I/O.
//
// The creation time, in Unix milliseconds, is q.Now() when q has a Now()
// time.Time method (as sqlitedb.Tx does, which follows the database clock)
// and the UTC wall clock otherwise (which tests cannot control). It returns
// an error wrapping [ErrInvalid] for a nil q, an empty Subject or an invalid
// table name, an error wrapping [ErrDuplicate] when m.ID already exists, and
// the database error otherwise. It is safe for concurrent use as far as q
// is.
func Enqueue(ctx context.Context, q Querier, m Message, opts ...EnqueueOption) (string, error) {
	if q == nil {
		return "", fmt.Errorf("%w: nil querier", ErrInvalid)
	}
	if m.Subject == "" {
		return "", fmt.Errorf("%w: empty subject", ErrInvalid)
	}
	cfg := enqueueConfig{table: DefaultTable, newID: newID}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if err := cfg.table.check(); err != nil {
		return "", err
	}
	id := m.ID
	if id == "" {
		id = cfg.newID()
	}
	headers := []byte("{}")
	if len(m.Headers) > 0 {
		var err error
		if headers, err = json.Marshal(m.Headers); err != nil {
			return "", fmt.Errorf("outbox: encode headers: %w", err)
		}
	}
	payload := m.Payload
	if payload == nil {
		payload = []byte{}
	}
	now := time.Now().UTC()
	if n, ok := q.(interface{ Now() time.Time }); ok {
		now = n.Now()
	}
	res, err := q.ExecContext(ctx, cfg.table.sql(`INSERT INTO {t} (id, subject, type, headers, payload, created_at, next_attempt_at)
VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`),
		id, m.Subject, m.Type, string(headers), payload, sqlitedb.Millis(now), sqlitedb.Millis(now))
	if err != nil {
		return "", fmt.Errorf("outbox: enqueue: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return "", fmt.Errorf("%w: %q", ErrDuplicate, id)
	}
	if cfg.relay != nil {
		if ac, ok := q.(interface{ AfterCommit(func()) }); ok {
			ac.AfterCommit(cfg.relay.Kick)
		}
	}
	return id, nil
}
