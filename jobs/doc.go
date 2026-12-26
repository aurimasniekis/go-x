// Package jobs is a durable background job queue on top of database/sql, with
// leases, deduplication, retries with backoff and panic recovery, plus
// Periodic, a panic-safe loop for recurring work, and Scheduler, a set of
// periodic tasks that can be listed and started.
//
// # Storing jobs
//
// Jobs live in one STRICT table, "jobs" by default (WithTable and SchemaFor
// pick another name), whose SQL is the Schema constant; Install runs it and
// fails with ErrSchemaMismatch when a table of that name has other columns,
// or hand Schema to a migration tool such as sqlmigrate and check the result
// with Verify. Job ids are "job_" and a lowercase ULID unless WithIDFunc says
// otherwise. The SQL is written
// for SQLite (question-mark placeholders, INTEGER Unix milliseconds, partial
// indexes, UPDATE ... RETURNING) and is tested only there. Claiming is safe
// against double claims on SQLite, whose single writer serializes statements;
// the claim statement also re-checks the job's state so that other databases
// accept the same syntax without handing one job to two runners, but verify
// that on your engine before relying on it. Pass the database's write pool to
// NewRunner (with sqlitedb, DB.Write).
//
// # Producing and running
//
// NewRunner returns a Runner. Runner.Register binds a kind to a Handler and a
// Spec (attempts and timeout); Runner.Enqueue inserts a job, in the caller's
// transaction when one is passed, so a job exists exactly when the change
// that caused it committed. An EnqueueOptions DedupKey keeps at most one
// queued or running job per kind and key. Runner.Run claims due jobs of the
// registered kinds, up to WithConcurrency at a time, and calls their
// handlers until its context ends; Runner.Wake makes it look for new work at
// once instead of at the next poll.
//
// # Leases, retries and shutdown
//
// Claiming marks a job running and sets a lease that lasts the kind's
// timeout plus WithLeaseGrace. A worker that dies leaves its job running
// until the lease expires; Runner.ReleaseOrphanedLeases, which Run also calls
// on every poll, then queues it again (or fails it when its attempts are
// spent). A handler that returns an error is retried after the delay of the
// WithBackoff policy until its attempts run out; Permanent stops retries at
// once, and an error marked with backoff.RetryAfter sets the delay itself. A
// panic in a handler is recovered and counts as a failed attempt. When Run's
// context ends it stops claiming and gives running handlers
// WithShutdownTimeout to finish before canceling them; a job canceled that
// way is queued again without using up an attempt. Run returns only after
// every handler has returned: a handler that ignores its context blocks it.
//
// # Periodic work
//
// Periodic calls one function every interval. NewScheduler takes several named
// Tasks instead: Scheduler.Run runs them, Scheduler.Status lists them and
// Scheduler.Start runs one now, never twice at once. Both keep their schedule
// in memory only.
//
// # Concurrency
//
// A Scheduler is safe for concurrent use, and its zero value has no tasks.
//
// A Runner is safe for concurrent use. Register must be called before Run;
// Enqueue, Wake, Get, Purge and ReleaseOrphanedLeases may be called at any
// time, from any goroutine, also while Run is active. Handlers run in their
// own goroutines and must be safe to run in parallel with each other. Without
// a WithLogger option the package logs nothing. Delivery is at least once: a
// handler may run again after a crash or a lost lease, so make handlers
// idempotent.
package jobs
