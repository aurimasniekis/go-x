package webhook

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/netpolicy"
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
	// MinEndpointTimeout and MaxEndpointTimeout bound [Endpoint.Timeout].
	MinEndpointTimeout = time.Second
	MaxEndpointTimeout = 5 * time.Minute
	// MaxEndpointAttempts is the largest [Endpoint.MaxAttempts]; the smallest
	// is 1.
	MaxEndpointAttempts = 100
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
	attemptHook             AttemptHook
	netPolicy               func(context.Context) (netpolicy.Policy, error)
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
// least 1. The default is [DefaultMaxAttempts]. [Endpoint.MaxAttempts]
// overrides it for one endpoint.
func WithMaxAttempts(n int) Option { return func(c *config) { c.maxAttempts = n } }

// WithTimeout bounds one send, from DNS lookup to the response; it must be
// positive. The default is [DefaultTimeout]. [Endpoint.Timeout] overrides it
// for one endpoint. A claimed delivery is leased for its send timeout plus 30
// seconds. A quarter of this value, not of an endpoint's own, is what makes a
// send slow (see [Hooks.Run]).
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

// AttemptHook is called in the transaction that records an attempt; see
// [WithAttemptHook]. d is the delivery as the attempt left it and a is the
// attempt, both as [Hooks.Deliveries] and [Hooks.Attempts] will return them.
// Neither holds a URL, a secret, the body or anything the receiver sent but
// the status code.
type AttemptHook func(ctx context.Context, q TxQuerier, d Delivery, a Attempt) error

// WithAttemptHook sets a function that runs in the transaction that records an
// attempt, so that an application can write to its change feed, or its own
// tables, together with the record; a nil f is ignored. Write through q only:
// another write on the same database waits for the lock that q holds. Defer
// anything outside the database with q.AfterCommit.
//
// The record does not depend on f. When f returns an error or panics, or the
// transaction with its writes cannot commit, everything f wrote is rolled
// back, the error is logged, and the attempt is recorded in a new transaction
// without calling f again. So an error never makes a delivery be sent again,
// and f is not told about that attempt again. f can run more than once for one
// attempt when the database is busy, with only the last run's writes kept.
//
// f runs on the goroutines of [Hooks.Run], several at a time for several
// attempts. It holds the database's write lock, so it must be quick, and ctx
// ends after 10 seconds: a function that ignores that for longer than 30
// seconds can let another process send the delivery again.
//
// It is called for recorded attempts only: not for a send cut off by a
// shutdown, not when the lease of a dead sender runs out, and not for
// [Hooks.Enqueue], [Hooks.Retry] or [Hooks.Purge].
func WithAttemptHook(f AttemptHook) Option {
	return func(c *config) {
		if f != nil {
			c.attemptHook = f
		}
	}
}

// WithNetworkPolicy makes f decide which URLs and addresses may be sent to,
// for rules that change while the Hooks is in use, such as rules kept in the
// application's settings. f replaces the policy given to [New] everywhere; a
// nil f is ignored.
//
// f is called at each attempt, after the delivery is claimed, so waiting
// deliveries and retries follow the rules of that moment. The check of the URL,
// the check of the address when connecting and the request of one attempt all
// use the policy of that one call. [Hooks.CreateEndpoint], and
// [Hooks.UpdateEndpoint] given a URL, call it too, with their ctx.
//
// When f returns an error or panics at an attempt, nothing is sent and the
// attempt fails with the class "network policy unavailable": it is recorded,
// counts and is retried like any other failure, and the error is logged. When
// an endpoint is saved, nothing is stored and the returned error wraps
// [ErrPolicy] and, for an error of f, that error.
//
// Each attempt makes a connection of its own, closed afterwards, so no
// connection opened under an earlier policy carries a later request.
//
// f runs on several goroutines at once. It must not write to the database of
// the Hooks or wait for its write connection: endpoints can be saved inside the
// caller's transaction, which holds it. So read the settings through a read
// connection; f then sees them as committed, without what that transaction
// has changed. At an attempt the ctx of f ends with the send timeout, which
// covers the call and the request together. The attempt then fails even if f
// has not returned, and f is left running until it does, so honor ctx.
//
// The returned value is used after f returns: do not change its slices later.
func WithNetworkPolicy(f func(context.Context) (netpolicy.Policy, error)) Option {
	return func(c *config) {
		if f != nil {
			c.netPolicy = f
		}
	}
}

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
// IDs, statuses and error classes, and the errors of the [AttemptHook] and of
// the function given to [WithNetworkPolicy]: no URL, secret or body of its own.
// Without it, and for nil, nothing is logged.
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
