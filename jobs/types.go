package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/ulid"
)

// State is where a job is in its life.
type State string

// Job states.
const (
	// StateQueued: waiting for its run time, or for a worker.
	StateQueued State = "queued"
	// StateRunning: claimed by a worker, under a lease.
	StateRunning State = "running"
	// StateSucceeded: the handler returned nil.
	StateSucceeded State = "succeeded"
	// StateFailed: attempts are spent, or the handler returned a Permanent
	// error.
	StateFailed State = "failed"
)

// Spec is the per-kind policy given to Runner.Register. The zero Spec is
// valid.
type Spec struct {
	// MaxAttempts is how many times a job of this kind runs before it
	// fails for good, the first run included. Zero means DefaultMaxAttempts.
	// Runner.Enqueue stamps it on the job, so changing it affects only
	// jobs enqueued afterwards.
	MaxAttempts int
	// Timeout bounds one handler call: the handler's context ends after
	// it. Zero means DefaultTimeout.
	Timeout time.Duration
}

// Handler runs one job. It returns nil on success, an error to retry later
// (or fail the job once attempts are spent), or a Permanent error to fail it
// at once. Its context carries the kind's timeout and is canceled when
// shutdown outlasts WithShutdownTimeout. A Handler must be safe to call from
// several goroutines, and must be idempotent: delivery is at least once.
type Handler func(ctx context.Context, job Job) error

// Job is a claimed job as a Handler sees it.
type Job struct {
	// ID identifies the job ("job_" and a lowercase ULID).
	ID string
	// Kind is the registered kind.
	Kind string
	// Payload is the bytes given to Enqueue.
	Payload []byte
	// Attempt is the number of this run, starting at 1.
	Attempt int
	// MaxAttempts is the limit this job was enqueued with.
	MaxAttempts int
	// CorrelationID is the value given to Enqueue, to tie the job to the
	// request that caused it; empty when none.
	CorrelationID string
	// RunAt is when the job was due, in UTC.
	RunAt time.Time
	// CreatedAt is when the job was enqueued, in UTC.
	CreatedAt time.Time
}

// UnmarshalPayload decodes the payload as JSON into v.
func (j Job) UnmarshalPayload(v any) error {
	if err := json.Unmarshal(j.Payload, v); err != nil {
		return fmt.Errorf("jobs: decode payload of %s: %w", j.ID, err)
	}
	return nil
}

// Info is the stored state of a job, as Runner.Get returns it.
type Info struct {
	Job
	// State is the job's state.
	State State
	// DedupKey is the key given to Enqueue; empty when none.
	DedupKey string
	// LastError is the error text of the latest failed attempt; empty after
	// a success.
	LastError string
	// LeaseUntil is when the lease of a running job ends; zero otherwise.
	LeaseUntil time.Time
	// UpdatedAt is when the job last changed, in UTC.
	UpdatedAt time.Time
}

// EnqueueOptions are the optional settings of Runner.Enqueue. The zero value
// enqueues a job that is due now.
type EnqueueOptions struct {
	// DedupKey, when set, makes Enqueue a no-op while a queued or running
	// job of the same kind has the same key; it returns that job's id.
	// A finished job no longer blocks the key.
	DedupKey string
	// RunAt is when the job becomes due. Zero means now.
	RunAt time.Time
	// MaxAttempts overrides the kind's Spec for this job; zero keeps it.
	MaxAttempts int
	// CorrelationID is passed through to the handler in Job.CorrelationID.
	CorrelationID string
}

// EventType names what happened to a job in an Event.
type EventType string

// Event types.
const (
	// EventStarted: a worker claimed the job and is about to call its
	// handler.
	EventStarted EventType = "started"
	// EventSucceeded: the handler returned nil.
	EventSucceeded EventType = "succeeded"
	// EventRetry: the attempt failed and the job is queued for Event.RetryAt.
	EventRetry EventType = "retry"
	// EventFailed: the job failed for good (Event.Err says why).
	EventFailed EventType = "failed"
	// EventPanic: the handler panicked; it is followed by EventRetry or
	// EventFailed for the same attempt.
	EventPanic EventType = "panic"
	// EventLeaseLost: the worker finished a job whose lease had been
	// released to another worker meanwhile; its result was discarded.
	EventLeaseLost EventType = "lease_lost"
	// EventReleased: a job of a dead worker was released after its lease
	// expired, or a job cut off by shutdown was queued again.
	EventReleased EventType = "released"
)

// Event describes one state change, for an Observer.
type Event struct {
	// Type says what happened.
	Type EventType
	// Job is the job concerned. For EventReleased only ID and Kind are set.
	Job Job
	// Err is the handler's error, or the panic, for failures and retries.
	Err error
	// Duration is how long the handler ran, for the events that end an
	// attempt.
	Duration time.Duration
	// RetryAt is when the job is due again, for EventRetry.
	RetryAt time.Time
}

// Observer receives Events, for metrics and tracing. It is called
// synchronously from worker goroutines, possibly in parallel, so it must be
// safe for concurrent use and fast. A panic in it is recovered.
type Observer interface {
	Observe(Event)
}

// ObserverFunc adapts a function to an Observer.
type ObserverFunc func(Event)

// Observe calls f(e).
func (f ObserverFunc) Observe(e Event) { f(e) }

type idKind struct{}

// Prefix is the prefix of job ids.
func (idKind) Prefix() ulid.Prefix { return "job" }
