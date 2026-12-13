package clock

import "time"

// Clock is a source of the current time and of one-shot timers.
//
// Accept a Clock wherever code reads the time or waits, and pass [System] in
// production and a [*Fake] or [Frozen] in tests. Implementations in this
// package return times in UTC.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// After returns a channel that receives a time once d has elapsed on
	// this clock. A d of zero or less fires at once.
	After(d time.Duration) <-chan time.Time
}

// System returns the wall clock, [Real]. It reads better at call sites than
// a composite literal: New(clock.System()).
func System() Real { return Real{} }

// Real is the wall clock. Its zero value is ready to use and safe for
// concurrent use.
type Real struct{}

// Now returns the current time in UTC.
//
// Converting to UTC drops the monotonic clock reading, so the result is a
// wall-clock timestamp meant for recording and comparing instants. To measure
// elapsed time in-process, keep using time.Now and time.Since.
func (Real) Now() time.Time { return time.Now().UTC() }

// After waits for d on the wall clock and then sends the current UTC time on
// the returned channel, like time.After.
func (Real) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	time.AfterFunc(d, func() { ch <- time.Now().UTC() })
	return ch
}

// Frozen is a clock whose Now always returns the same instant, At in UTC,
// while its timers run on the wall clock. Use it where output must be stable
// (golden files, screenshots, demos) but background loops must still tick.
// For tests that control timers too, use [Fake].
//
// The zero value reports the zero time. Frozen is a value type and safe for
// concurrent use.
type Frozen struct {
	// At is the instant Now reports.
	At time.Time
}

// Now returns f.At in UTC, without a monotonic clock reading.
func (f Frozen) Now() time.Time { return f.At.UTC() }

// After waits for d on the wall clock, like [Real.After], and then sends
// f.At in UTC, the only time this clock knows.
func (f Frozen) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	at := f.Now()
	time.AfterFunc(d, func() { ch <- at })
	return ch
}
