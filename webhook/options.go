package webhook

import (
	"log/slog"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
)

// Defaults of the options of [New].
const (
	// DefaultHeaderPrefix starts the Event-Id, Event-Type, Delivery-Id and
	// Attempt request headers.
	DefaultHeaderPrefix = "X-Webhook-"
	// DefaultSignatureHeader carries the signature made by [Sign].
	DefaultSignatureHeader = "X-Webhook-Signature"
	// DefaultMaxAttempts is how many times a delivery is sent before it
	// fails. With the default backoff that takes about a day.
	DefaultMaxAttempts = 14
	// DefaultTimeout bounds one send.
	DefaultTimeout = 10 * time.Second
	// DefaultConcurrency is how many sends [Hooks.Run] makes at once.
	DefaultConcurrency = 8
	// DefaultRetention is how long [Hooks.Run] keeps finished deliveries.
	DefaultRetention = 30 * 24 * time.Hour
)

// defaultBackoff is 30 s doubling to 6 h, spread by half around each delay.
func defaultBackoff() backoff.Policy {
	return backoff.Policy{Base: 30 * time.Second, Max: 6 * time.Hour, Jitter: 0.5, JitterMode: backoff.JitterSymmetric}
}

// Option configures [New].
type Option func(*config)

type config struct {
	prefix, signatureHeader string
	policy                  backoff.Policy
	maxAttempts             int
	timeout                 time.Duration
	concurrency             int
	retention               time.Duration
	tables                  Tables
	clk                     clock.Clock
	log                     *slog.Logger
}

// WithHeaderPrefix sets the prefix of the Event-Id, Event-Type, Delivery-Id
// and Attempt request headers. The default is [DefaultHeaderPrefix].
func WithHeaderPrefix(prefix string) Option { return func(c *config) { c.prefix = prefix } }

// WithSignatureHeader sets the name of the signature header. The default is
// [DefaultSignatureHeader]. It does not follow [WithHeaderPrefix].
func WithSignatureHeader(name string) Option {
	return func(c *config) { c.signatureHeader = name }
}

// WithBackoff sets the pause before the n-th retry, p.Delay(n). The default is
// 30 seconds doubling to 6 hours with symmetric jitter of 0.5. Zero fields of
// p take the defaults of the backoff package, not these. p.Max also caps how
// long a receiver's Retry-After is honored.
func WithBackoff(p backoff.Policy) Option { return func(c *config) { c.policy = p } }

// WithMaxAttempts sets how many times a delivery is sent before it fails; at
// least 1. The default is [DefaultMaxAttempts].
func WithMaxAttempts(n int) Option { return func(c *config) { c.maxAttempts = n } }

// WithTimeout bounds one send, from DNS lookup to the response; it must be
// positive. The default is [DefaultTimeout]. A claimed delivery is leased for
// this long plus 30 seconds.
func WithTimeout(d time.Duration) Option { return func(c *config) { c.timeout = d } }

// WithConcurrency sets how many sends [Hooks.Run] makes at once; at least 1.
// The default is [DefaultConcurrency]. See [Hooks.Run] for how endpoints share
// them. With 1 there is nothing to share, and a slow receiver delays the
// others. The limits hold for each Run, not for all Runs on a database
// together.
func WithConcurrency(n int) Option { return func(c *config) { c.concurrency = n } }

// WithRetention sets how long [Hooks.Run] keeps finished deliveries before it
// purges them; it must be positive. The default is [DefaultRetention].
func WithRetention(d time.Duration) Option { return func(c *config) { c.retention = d } }

// WithTables sets the table names; see [Tables]. Create them with
// [Tables.Install] or [SchemaFor] for the same value.
func WithTables(t Tables) Option { return func(c *config) { c.tables = t } }

// WithClock sets the time source and timers. The default is the system clock;
// nil is ignored.
func WithClock(clk clock.Clock) Option {
	return func(c *config) {
		if clk != nil {
			c.clk = clk
		}
	}
}

// WithLogger sets the logger. It gets failed sends and database errors, with
// IDs, statuses and error classes only: no URL, secret or body. Without it,
// and for nil, nothing is logged.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.log = l } }

// validHeaderName reports whether s is an HTTP field name.
func validHeaderName(s string) bool {
	if s == "" || len(s) > maxNameLen {
		return false
	}
	for _, c := range []byte(s) {
		if !isWordByte(c) && !strings.ContainsRune("!#$%&'*+-.^`|~", rune(c)) {
			return false
		}
	}
	return true
}
