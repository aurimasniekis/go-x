package cron

import (
	"slices"
	"strconv"
	"time"
)

// maxWindow caps the backward window so doubling can never overflow.
const maxWindow = 100 * 365 * 24 * time.Hour

// MaxScan bounds the work [Missed] does: it examines at most MaxScan
// occurrences at a time, and a [CatchUp] count above MaxScan is treated as
// MaxScan. The length of the outage never changes which occurrences are
// returned: they are always the latest ones before now.
const MaxScan = 1 << 20

// Policy says which missed runs to execute after downtime. The zero value
// is [Skip]. Policy is a plain value and safe for concurrent use.
type Policy int

const (
	// Skip runs nothing for missed occurrences.
	Skip Policy = 0
	// Once runs only the most recent missed occurrence. It equals
	// CatchUp(1).
	Once Policy = 1
)

// CatchUp returns the policy that runs the n most recent missed occurrences,
// oldest first. A value of n below 1 is [Skip].
func CatchUp(n int) Policy {
	if n < 1 {
		return Skip
	}
	return Policy(n)
}

// String returns "skip", "once" or "catch_up(n)".
func (p Policy) String() string {
	switch {
	case p <= Skip:
		return "skip"
	case p == Once:
		return "once"
	}
	return "catch_up(" + strconv.Itoa(int(p)) + ")"
}

// Missed returns the occurrences of s that p says to run: those after last
// and not after now, limited to the most recent ones the policy allows and returned
// oldest first. Skip, a schedule with no such occurrence, and now not after
// last all return nil.
//
// last is the last occurrence already handled and now the current time.
// Missed does not decide which occurrences count as late: pass the time
// you want treated as the end of the window, for example now minus a grace
// period, so a run that is merely due is left to the normal path. A zero last
// (the schedule never ran) means every occurrence up to now is missed, and
// the policy still limits the result to the latest ones. At most [MaxScan]
// occurrences are examined at a time.
func Missed(p Policy, last, now time.Time, s Schedule) []time.Time {
	if p < Once || !now.After(last) {
		return nil
	}
	keep := min(int(p), MaxScan)
	// Walk backwards from now in windows (lo, hi] that grow while they hold
	// too few occurrences and shrink when one holds more than MaxScan.
	var segs [][]time.Time // newest segment first
	total := 0
	hi, w := now, time.Hour
	for total < keep {
		// Compare instants, never durations: hi.Sub(last) saturates for a
		// very old or zero last.
		lo, final := hi.Add(-w), false
		if !lo.After(last) {
			lo, final = last, true
		}
		seg, ok := scan(s, lo, hi)
		if !ok && w > time.Second { // more than MaxScan: narrow
			w /= 2
			continue
		}
		// !ok with w <= 1s cannot happen: every schedule fires at most once
		// a second ([MinInterval], and cron has minute resolution), so a
		// window of one second or less holds at most one occurrence.
		if len(seg) > 0 {
			segs = append(segs, seg)
			total += len(seg)
		}
		if final {
			break
		}
		hi = lo
		if len(seg) == 0 || total < keep {
			w = min(w*2, maxWindow)
		}
	}
	out := make([]time.Time, 0, min(total, keep))
	for _, seg := range slices.Backward(segs) {
		out = append(out, seg...)
	}
	return out[max(0, len(out)-keep):]
}

// scan returns the occurrences in (lo, hi], or false when there are more than
// MaxScan of them.
func scan(s Schedule, lo, hi time.Time) ([]time.Time, bool) {
	var out []time.Time
	for t := s.Next(lo); !t.IsZero() && !t.After(hi); t = s.Next(t) {
		if len(out) == MaxScan {
			return nil, false
		}
		out = append(out, t)
	}
	return out, true
}
