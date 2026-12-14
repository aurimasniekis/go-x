package audit

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"sync"
)

// Sink stores or forwards audit events. Write gets an event completed by a
// [Recorder] and must keep every field as given: [audittest.Run] checks
// that. Write may be called concurrently; it should return an error when
// the event was not stored, and must not keep or change e.Details after it
// returns (copy the map if you keep it).
//
// [audittest.Run]: https://pkg.go.dev/github.com/aurimasniekis/go-x/audit/audittest#Run
type Sink interface {
	Write(ctx context.Context, e Event) error
}

// Querier is the part of a database handle a transactional sink needs. It
// is satisfied by *sql.DB, *sql.Tx, *sql.Conn and go-x sqlitedb.Tx; every
// module declares its own identical copy (see the transactions guide in
// the repository docs). A sink never begins, commits or rolls back a
// transaction on a Querier and never keeps it after the call returns.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxSink is a [Sink] that can also write an event in the caller's SQL
// transaction, so the event commits or rolls back with the change it
// describes. WriteTx has the rules of [Sink.Write] and uses q for the
// duration of the call only. A sink that is not backed by SQL (such as
// [MemorySink]) ignores q, and may be given a nil one.
type TxSink interface {
	Sink
	WriteTx(ctx context.Context, q Querier, e Event) error
}

// ErrTxUnsupported is returned by [Recorder.RecordTx] and by the WriteTx
// method of a [Tee] when a sink does not implement [TxSink]. The event is
// not written anywhere: falling back to a write outside the transaction
// would break the caller's atomicity.
var ErrTxUnsupported = errors.New("audit: sink does not support transactions")

// SinkFunc adapts a function to a [Sink].
type SinkFunc func(ctx context.Context, e Event) error

// Write calls f(ctx, e).
func (f SinkFunc) Write(ctx context.Context, e Event) error { return f(ctx, e) }

// Tee returns a Sink that writes every event to each of sinks in order,
// skipping nil ones. It tries every sink even when one fails and returns
// the failures joined with errors.Join, or nil. It is safe for concurrent
// use if each sink is. The result also implements [TxSink]; its WriteTx
// returns [ErrTxUnsupported] unless every sink does.
func Tee(sinks ...Sink) Sink {
	return tee(sinks)
}

type tee []Sink

// WriteTx writes e to every sink in q's transaction. It returns
// [ErrTxUnsupported], before writing anything, when a non-nil sink is not a
// [TxSink].
func (t tee) WriteTx(ctx context.Context, q Querier, e Event) error {
	txs := make([]TxSink, 0, len(t))
	for _, s := range t {
		if s == nil {
			continue
		}
		ts, ok := s.(TxSink)
		if !ok {
			return ErrTxUnsupported
		}
		txs = append(txs, ts)
	}
	var errs []error
	for _, ts := range txs {
		if err := ts.WriteTx(ctx, q, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (t tee) Write(ctx context.Context, e Event) error {
	var errs []error
	for _, s := range t {
		if s == nil {
			continue
		}
		if err := s.Write(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// MemorySink keeps events in memory, in write order. It is meant for tests
// and examples: it never forgets an event, so don't use it for a
// long-running program's audit log.
//
// Write copies the event's details map (the top level only; nested maps and
// slices are shared). The zero MemorySink is ready to use. A MemorySink is
// safe for concurrent use and must not be copied after first use.
type MemorySink struct {
	mu     sync.Mutex
	events []Event
}

// Write appends e and returns nil.
func (m *MemorySink) Write(_ context.Context, e Event) error {
	e.Details = maps.Clone(e.Details)
	m.mu.Lock()
	m.events = append(m.events, e)
	m.mu.Unlock()
	return nil
}

// WriteTx is [MemorySink.Write]; the memory sink has no transaction, so q is
// ignored and may be nil. It returns nil. The event is recorded at once and is
// not removed when the caller's transaction rolls back; the method exists for
// tests.
func (m *MemorySink) WriteTx(ctx context.Context, _ Querier, e Event) error {
	return m.Write(ctx, e)
}

// Events returns a copy of the events written so far, oldest first. Each
// event's details map is copied too.
func (m *MemorySink) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Event, len(m.events))
	for i := range m.events {
		out[i] = m.events[i]
		out[i].Details = maps.Clone(m.events[i].Details)
	}
	return out
}

// Len returns the number of events written so far.
func (m *MemorySink) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events)
}

// Reset forgets every event.
func (m *MemorySink) Reset() {
	m.mu.Lock()
	m.events = nil
	m.mu.Unlock()
}
