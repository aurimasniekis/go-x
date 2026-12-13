package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func macro(s string) (string, bool) {
	switch s {
	case "@yearly", "@annually":
		return "0 0 1 1 *", true
	case "@monthly":
		return "0 0 1 * *", true
	case "@weekly":
		return "0 0 * * 0", true
	case "@daily", "@midnight":
		return "0 0 * * *", true
	case "@hourly":
		return "0 * * * *", true
	}
	return "", false
}

// nameValue maps a month (kind "month", JAN=1) or weekday (kind "dow",
// SUN=0) name to its number.
func nameValue(kind, s string) (int, bool) {
	var names []string
	base := 0
	switch kind {
	case "month":
		names, base = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}, 1
	case "dow":
		names = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
	}
	s = strings.ToLower(s)
	for i, n := range names {
		if n == s {
			return i + base, true
		}
	}
	return 0, false
}

// fields holds the allowed values of each field as bit sets. domStar and
// dowStar record whether the day fields started with a wildcard, which
// decides how they combine.
type fields struct {
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool
}

func parseFields(expr string) (fields, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return fields{}, fmt.Errorf("%w: want 5 fields (minute hour day-of-month month day-of-week), got %d", ErrInvalidSpec, len(parts))
	}
	var f fields
	var err error
	if f.minute, _, err = parseField(parts[0], "minute", 0, 59, ""); err != nil {
		return fields{}, err
	}
	if f.hour, _, err = parseField(parts[1], "hour", 0, 23, ""); err != nil {
		return fields{}, err
	}
	if f.dom, f.domStar, err = parseField(parts[2], "day-of-month", 1, 31, ""); err != nil {
		return fields{}, err
	}
	if f.month, _, err = parseField(parts[3], "month", 1, 12, "month"); err != nil {
		return fields{}, err
	}
	if f.dow, f.dowStar, err = parseField(parts[4], "day-of-week", 0, 7, "dow"); err != nil {
		return fields{}, err
	}
	if f.dow&(1<<7) != 0 { // 7 is Sunday, like 0
		f.dow = f.dow&^(1<<7) | 1
	}
	return f, nil
}

// parseField parses a comma list of "*", "?", "n", "a-b", "*/s", "a/s" and
// "a-b/s". star reports a leading wildcard.
func parseField(s, name string, lo, hi int, names string) (set uint64, star bool, err error) {
	if s == "?" {
		s = "*"
	}
	star = strings.HasPrefix(s, "*")
	for item := range strings.SplitSeq(s, ",") {
		bitsOf, err := parseItem(item, lo, hi, names)
		if err != nil {
			return 0, false, fmt.Errorf("%s field %q: %w", name, s, err)
		}
		set |= bitsOf
	}
	return set, star, nil
}

func parseItem(item string, lo, hi int, names string) (uint64, error) {
	if item == "" {
		return 0, fmt.Errorf("%w: empty list item", ErrInvalidSpec)
	}
	rng, stepText, hasStep := strings.Cut(item, "/")
	step := 1
	if hasStep {
		n, err := strconv.Atoi(stepText)
		if err != nil || n <= 0 || stepText[0] == '+' {
			return 0, fmt.Errorf("%w: step %q must be a positive number", ErrInvalidSpec, stepText)
		}
		step = n
	}
	start, end := lo, hi
	if rng != "*" {
		a, b, isRange := strings.Cut(rng, "-")
		var err error
		if start, err = parseValue(a, names); err != nil {
			return 0, err
		}
		end = start
		if isRange {
			if names == "dow" && strings.EqualFold(b, "sun") {
				end = 7 // "mon-sun" ends on Sunday
			} else if end, err = parseValue(b, names); err != nil {
				return 0, err
			}
		} else if hasStep {
			end = hi // "5/10" means 5-max/10
		}
	}
	if start < lo || end > hi {
		return 0, fmt.Errorf("%w: %q is outside %d-%d", ErrInvalidSpec, item, lo, hi)
	}
	if start > end {
		return 0, fmt.Errorf("%w: range %q runs backwards", ErrInvalidSpec, item)
	}
	var set uint64
	for v := start; v <= end; v += step {
		set |= 1 << uint(v)
		if step > end-v { // also stops v += step from overflowing
			break
		}
	}
	return set, nil
}

func parseValue(s string, names string) (int, error) {
	if v, ok := nameValue(names, s); ok {
		return v, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || s[0] == '+' || s[0] == '-' {
		return 0, fmt.Errorf("%w: %q is not a number or name", ErrInvalidSpec, s)
	}
	return n, nil
}

func has(set uint64, v int) bool { return set&(1<<uint(v)) != 0 }

// dayMatches applies the classic rule: when both day fields are restricted
// either may match; otherwise both must.
func (f fields) dayMatches(n time.Time) bool {
	dom, dow := has(f.dom, n.Day()), has(f.dow, int(n.Weekday()))
	if !f.domStar && !f.dowStar {
		return dom || dow
	}
	return dom && dow
}

// searchYears bounds how far next looks ahead; it covers the longest gap
// between two 29 Februaries.
const searchYears = 9

// next returns the first matching minute strictly after w. w and the result
// are naive wall-clock values carried in UTC.
func (f fields) next(w time.Time) (time.Time, bool) {
	n := w.Truncate(time.Minute).Add(time.Minute)
	limit := w.AddDate(searchYears, 0, 0)
	for n.Before(limit) {
		switch {
		case !has(f.month, int(n.Month())):
			n = time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		case !f.dayMatches(n):
			n = time.Date(n.Year(), n.Month(), n.Day()+1, 0, 0, 0, 0, time.UTC)
		case !has(f.hour, n.Hour()):
			n = n.Truncate(time.Hour).Add(time.Hour)
		case !has(f.minute, n.Minute()):
			n = n.Add(time.Minute)
		default:
			return n, true
		}
	}
	return time.Time{}, false
}
