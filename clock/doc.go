// Package clock provides an injectable time source that reports UTC, test
// clocks, and helpers for storing instants as integer microseconds.
//
// # Clocks
//
// Code that reads the time or waits takes a [Clock]: Now for the current
// time and After for a one-shot timer. Three implementations cover the usual
// needs:
//
//   - [System] (the [Real] type) is the wall clock. Now returns UTC.
//   - [Frozen] always reports one instant but runs its timers on the wall
//     clock: for golden output and demos whose loops must still tick.
//   - [Fake] moves only when a test calls [Fake.Advance] or [Fake.Set],
//     which fire due timers in deadline order. [Fake.Waiters] and
//     [Fake.AwaitWaiters] let a test wait until the code under test is
//     blocked on a timer, so tests need no sleeps.
//
// Every time the Now methods return is in UTC and carries no monotonic clock
// reading, so values compare, format and persist the same way everywhere.
//
// # Storage
//
// [Micros] and [FromMicros] convert between a time and microseconds since
// the Unix epoch, a compact, sortable form for integer database columns.
// FromMicros returns UTC.
//
// # Zero values and concurrency
//
// The zero [Real], [Frozen] and [Fake] are ready to use; the zero Fake
// starts at the zero time. All are safe for concurrent use; a Fake must not
// be copied after first use.
package clock
