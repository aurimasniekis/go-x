package webhook

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

// ID prefixes: each ID is a prefix, "_" and a lowercase ULID.
const (
	endpointPrefix = "whe"
	eventPrefix    = "whv"
	deliveryPrefix = "whd"
	attemptPrefix  = "wha"
)

// Sealer encrypts endpoint secrets before they are stored. Seal and Open bind
// aad to the ciphertext: Open fails for any other aad. keyring.Keyring.Sealer
// satisfies it. Implementations must be safe for concurrent use.
type Sealer interface {
	Seal(aad, plaintext []byte) ([]byte, error)
	Open(aad, sealed []byte) ([]byte, error)
}

// Hooks stores endpoints, events and deliveries and sends the deliveries.
// Make it with [New]; the zero value is not usable. It is safe for concurrent
// use.
type Hooks struct {
	db     *sqlitedb.DB
	sealer Sealer
	policy netpolicy.Policy
	cfg    config
	names  *strings.Replacer
	client *http.Client
	ids    *ulid.Generator
	wake   chan struct{}
}

// New returns a Hooks over db, whose tables must exist (see [Install]). s
// seals endpoint secrets and p decides which URLs and addresses may be sent
// to; the zero netpolicy.Policy allows https to public addresses only.
// [WithNetworkPolicy] replaces p with rules that can change. It
// returns an error wrapping [ErrInvalidOption] for a nil db or sealer or an
// option out of range.
func New(db *sqlitedb.DB, s Sealer, p netpolicy.Policy, opts ...Option) (*Hooks, error) {
	cfg := config{
		prefix:          DefaultHeaderPrefix,
		signatureHeader: DefaultSignatureHeader,
		policy:          defaultBackoff(),
		maxAttempts:     DefaultMaxAttempts,
		timeout:         DefaultTimeout,
		concurrency:     DefaultConcurrency,
		retention:       DefaultRetention,
		clk:             clock.System(),
	}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if db == nil || s == nil {
		return nil, fmt.Errorf("%w: nil database or sealer", ErrInvalidOption)
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	t, err := cfg.tables.resolve()
	if err != nil {
		return nil, err
	}
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	return &Hooks{
		db:     db,
		sealer: s,
		policy: p,
		cfg:    cfg,
		names:  strings.NewReplacer("{e}", t.Endpoints, "{v}", t.Events, "{d}", t.Deliveries, "{a}", t.Attempts),
		// Each send has its own deadline; the client's only has to allow the
		// longest one.
		client: p.Client(max(cfg.timeout, MaxEndpointTimeout)),
		ids:    ulid.NewGenerator(ulid.WithClock(cfg.clk.Now)),
		wake:   make(chan struct{}, 1),
	}, nil
}

func (c *config) check() error {
	switch {
	case c.maxAttempts < 1:
		return fmt.Errorf("%w: max attempts %d", ErrInvalidOption, c.maxAttempts)
	case c.timeout <= 0:
		return fmt.Errorf("%w: timeout %v", ErrInvalidOption, c.timeout)
	case c.concurrency < 1:
		return fmt.Errorf("%w: concurrency %d", ErrInvalidOption, c.concurrency)
	case c.retention <= 0:
		return fmt.Errorf("%w: retention %v", ErrInvalidOption, c.retention)
	}
	if err := c.policy.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	used := map[string]bool{"content-type": true, "content-length": true, "host": true, "user-agent": true}
	for _, name := range []string{c.prefix + "Event-Id", c.prefix + "Event-Type", c.prefix + "Delivery-Id", c.prefix + "Attempt", c.signatureHeader} {
		low := strings.ToLower(name)
		if !validHeaderName(name) || used[low] {
			return fmt.Errorf("%w: header name %q", ErrInvalidOption, name)
		}
		used[low] = true
	}
	return nil
}

// sql puts the table names into a query template.
func (h *Hooks) sql(q string) string { return h.names.Replace(q) }

func (h *Hooks) newID(prefix string) string {
	id, _ := h.ids.NewPrefixed(prefix) // the prefixes are valid constants
	return id
}

// kick wakes Run. It never blocks.
func (h *Hooks) kick() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *Hooks) now() int64 { return sqlitedb.Millis(h.cfg.clk.Now()) }

// timeOf is sqlitedb.FromMillis with 0 meaning not set.
func timeOf(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return sqlitedb.FromMillis(ms)
}

// each runs a query and calls scan for every row.
func each(ctx context.Context, q Querier, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	defer func() { _ = rows.Close() }() // read only; Err reports failures
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read rows: %w", err)
	}
	return nil
}
