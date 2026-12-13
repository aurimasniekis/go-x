package cron

import (
	"strconv"
	"time"
)

// MaxScan is the most occurrences [Missed] examines in one call. A longer
// outage than MaxScan occurrences returns the last occurrences of the first
// MaxScan after last instead of the very latest ones.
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
// period, so a run that is merely due is left to the normal path. At most
// [MaxScan] occurrences are examined.
func Missed(p Policy, last, now time.Time, s Schedule) []time.Time {
	if p < Once || !now.After(last) {
		return nil
	}
	keep := int(p)
	var window []time.Time // ring of the latest keep occurrences
	total := 0
	t := last
	for range MaxScan {
		t = s.Next(t)
		if t.IsZero() || t.After(now) {
			break
		}
		if len(window) < keep {
			window = append(window, t)
		} else {
			window[total%keep] = t
		}
		total++
	}
	if total <= keep {
		return window
	}
	out := make([]time.Time, 0, keep) // unroll the ring, oldest first
	for i := range keep {
		out = append(out, window[(total+i)%keep])
	}
	return out
}
