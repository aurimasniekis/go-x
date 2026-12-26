package ical

import "time"

// CountInstances runs the rule of ev the way expansion does, to the end of the
// series or the first limit, and returns how many instances the rule engine
// handed out and the wall-clock start (UTC fields) of the last one. Tests
// bound the work by these counts instead of by the clock.
func CountInstances(ev Event) (n int, last time.Time, err error) {
	e, err := newEngine(ev, time.UTC)
	if err != nil {
		return 0, time.Time{}, err
	}
	err = e.rule.iterate(e.ev.Start.Wall(), func(t time.Time) bool {
		n++
		last = t
		return true
	})
	return n, last, err
}
