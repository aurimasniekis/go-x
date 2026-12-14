// Package backoff computes exponential retry delays with jitter and a cap,
// and retries a function with them.
//
// # Delays
//
// A [Policy] describes the schedule: the delay after the first failure
// (Base), the growth per further failure (Factor), the cap (Max) and how
// much of each delay is randomized (Jitter, in the JitterMode chosen:
// subtracted by default, or spread both ways with [JitterSymmetric]).
// [Policy.Delay]
// returns the wait after a given number of consecutive failures. It suits
// code that stores its retry schedule, such as an outbox relay or a job
// table with a next-attempt column: record the failure count, and set the
// next attempt to now plus Delay(failures, nil).
//
// # Retrying a call
//
// [Retry] calls a function until it succeeds, waiting between calls. It
// stops early when the function returns a [Permanent] error or the context
// ends, and after [DefaultMaxAttempts] calls unless [WithMaxAttempts] says
// otherwise. An error marked with [RetryAfter] sets the next wait itself,
// for servers that say when to come back. [WithAfter] and [WithRand] make
// a run deterministic in tests, and [WithOnRetry] observes each retry.
//
// # Zero values and concurrency
//
// The zero Policy is ready to use: one second after the first failure,
// doubling, capped at five minutes, without jitter. A Policy is a plain
// value, safe to share between goroutines. Retry keeps no state between
// calls and is safe for concurrent use when the functions passed to it
// are.
package backoff
