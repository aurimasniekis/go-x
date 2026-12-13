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

// After is time.After: it waits for d on the wall clock and then sends the
// current time on the returned channel. Because it returns the standard
// library's channel, an abandoned call is garbage collected without waiting
// for d to elapse, which matters in select loops that usually leave through
// another case. The time it sends is therefore not converted: it is in the
// local zone and carries a monotonic reading. Call UTC on it if you record
// it; Real.Now always returns UTC.
func (Real) After(d time.Duration) <-chan time.Time { return time.After(d) }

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

// After waits for d on the wall clock and then sends f.At in UTC, the only
// time this clock knows.
//
// Unlike [Real.After], the timer stays reachable until d has elapsed even if
// the caller abandons the channel, because it has to send f.At. Avoid huge
// durations in loops that abandon the channel.
func (f Frozen) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	at := f.Now()
	time.AfterFunc(d, func() { ch <- at })
	return ch
}
