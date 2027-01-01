package approval

import (
	"context"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/pubsub"
)

// Defaults of [New].
const (
	// DefaultMaxPending is how many pending requests one requester of a
	// tenant may have.
	DefaultMaxPending = 20
	// DefaultPollInterval is how often [Manager.Wait] reads the store when no
	// hint arrives.
	DefaultPollInterval = time.Second
)

// Administrator says whether actor may end requests like op without being an
// approver or the requester. An error refuses. It must be safe for concurrent
// use.
type Administrator func(ctx context.Context, actor string, op Operation) (bool, error)

// Option configures a [Manager].
type Option func(*Manager)

// WithClock sets the source of time and timers. The default is [clock.System].
// A nil clock keeps the default.
func WithClock(c clock.Clock) Option {
	return func(m *Manager) {
		if c != nil {
			m.clock = c
		}
	}
}

// WithAdministrator lets the people isAdmin names end any pending or approved
// request with [Manager.Revoke]. Their revocations are recorded with the
// reason "administrator". By default, and with nil, there are none.
func WithAdministrator(isAdmin Administrator) Option {
	return func(m *Manager) { m.administrator = isAdmin }
}

// WithRecorder records an audit event for every change and every refused vote,
// cancel, revocation or use. By default nothing is recorded. Arguments that
// are invalid in themselves are not events. In a Tx method a sink that
// implements audit.TxSink writes a refusal in the caller's transaction, so it
// is lost when that is rolled back.
//
// A request, an approving vote and a use are refused, and nothing is stored,
// when their event cannot be recorded, unless [Requirement].AuditBestEffort is
// set. A rejection, cancellation, revocation, invalidation and a requirement
// that reopens a request only take authority away, so they are stored anyway.
// Every loss goes to [WithAuditErrorHandler].
//
// With a [SQLiteStore], a sink that implements audit.TxSink is written in the
// same transaction, so it must use the same database. A sink that does not is
// written while that transaction is open, so it must not write to the same
// database, and its event stays if the commit then fails.
func WithRecorder(r *audit.Recorder) Option { return func(m *Manager) { m.recorder = r } }

// WithAuditErrorHandler sets a function told about every audit event that
// could not be recorded, to log or count the loss. The default ignores them.
// It must not call the Manager.
func WithAuditErrorHandler(fn func(ctx context.Context, e audit.Event, err error)) Option {
	return func(m *Manager) { m.auditError = fn }
}

// WithBus publishes a [Change] to bus after every stored change, with the
// request ID as the topic. [Manager.Wait] also listens to it. The default is a
// private bus. A bus drops events for slow subscribers and does not cross
// processes, so a Change is only a hint. A nil bus keeps the default.
//
// A Tx method publishes only when its Querier has an AfterCommit method, as
// sqlitedb.Tx does; otherwise nothing is published and Wait finds the change
// by polling.
func WithBus(bus *pubsub.Bus[Change]) Option {
	return func(m *Manager) {
		if bus != nil {
			m.bus = bus
		}
	}
}

// WithMaxPending limits the pending requests one requester of a tenant may
// have. The default is [DefaultMaxPending]; n must be positive.
func WithMaxPending(n int) Option { return func(m *Manager) { m.maxPending = n } }

// WithPollInterval sets how often [Manager.Wait] reads the store when no hint
// arrives. The default is [DefaultPollInterval]; d must be positive.
func WithPollInterval(d time.Duration) Option { return func(m *Manager) { m.poll = d } }

// WithIDFunc sets how request IDs are made. The default is "apr_" followed by
// a lowercase ULID. The function must return a new non-empty ID on every call
// and be safe for concurrent use.
func WithIDFunc(fn func() (string, error)) Option {
	return func(m *Manager) {
		if fn != nil {
			m.newID = fn
		}
	}
}
