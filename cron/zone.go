package cron

import "time"

// wall returns t's wall-clock fields (to the minute) as a UTC time.
func wall(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
}

func offsetAt(loc *time.Location, unix int64) int {
	_, off := time.Unix(unix, 0).In(loc).Zone()
	return off
}

// resolve maps a naive wall-clock time n (carried in UTC) to an instant in
// loc. A time that happens twice resolves to its first occurrence; a time
// that does not exist resolves to the first instant after the gap.
func resolve(loc *time.Location, n time.Time) time.Time {
	u := n.Unix()
	const day = 24 * 60 * 60
	before, after := offsetAt(loc, u-day), offsetAt(loc, u+day)
	c1, c2 := u-int64(before), u-int64(after) // candidates under each offset
	ok1 := offsetAt(loc, c1) == int(u-c1)
	ok2 := offsetAt(loc, c2) == int(u-c2)
	switch {
	case ok1 && ok2:
		return time.Unix(min(c1, c2), 0)
	case ok1:
		return time.Unix(c1, 0)
	case ok2:
		return time.Unix(c2, 0)
	case before == after:
		return time.Unix(c1, 0)
	}
	// Gap: the offset changes between the two candidates. Find the first
	// second that already has the new offset.
	lo, hi := min(c1, c2), max(c1, c2)
	newOff := offsetAt(loc, hi)
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if offsetAt(loc, mid) == newOff {
			hi = mid
		} else {
			lo = mid
		}
	}
	return time.Unix(hi, 0)
}
