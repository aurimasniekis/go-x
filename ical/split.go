package ical

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

var (
	// ErrNotInstance is returned by [SplitRecurrence] when the split point
	// is not an instance of the series.
	ErrNotInstance = errors.New("ical: time is not an instance of the series")
	// ErrSplitAtStart is returned by [SplitRecurrence] when the split point
	// is the first instance: there is nothing to keep in the head series.
	ErrSplitAtStart = errors.New("ical: cannot split at the first instance")
)

// SplitRecurrence implements a "this and future" edit. It splits the series of
// master at the instance starting at at, and returns the head series, which
// keeps the instances before at, and the tail series, which starts at at.
//
// The head has the same start and rule, with COUNT replaced by an UNTIL just
// before at: one second earlier, in UTC (or without Z for a floating time),
// or the previous day for an all-day series. The tail's rule is the same, and
// when it had a COUNT the tail keeps what remains of it. An UNTIL is kept as
// is. The tail has the master's length. RDATEs and EXDATEs are divided
// between the two series by their start. Overrides are not part of an Event:
// assign the ones whose RecurrenceID is at or after at to the tail, the others
// to the head.
//
// The tail starts at at when at is an instance the rule generates. When at is
// an RDATE the rule does not generate, or a local time inside a
// spring-forward gap (which is shifted after the gap, see [Expand]), the
// tail's DTSTART is the next rule instance with an existing wall-clock time,
// so its rule keeps the master's wall clock and weekday, and at stays an
// instance of the tail as an RDATE. When no rule instance is left, the tail
// has no rule and starts at at. Edits that apply to the tail (a new title, a
// new start time) are made by the caller on the returned tail.
//
// at must be an instance the rule generates (or an RDATE) and not the first
// instance, otherwise the errors are [ErrNotInstance], [ErrSplitAtStart] or,
// for an event without a rule, [ErrNoRecurrence]. loc places floating times
// and dates when comparing instants (nil means UTC). SplitRecurrence is safe
// for concurrent use.
func SplitRecurrence(master Event, at EventTime, loc *time.Location) (head, tail Event, err error) {
	e, err := newEngine(master, loc)
	if err != nil {
		return Event{}, Event{}, err
	}
	if e.rule == nil {
		return Event{}, Event{}, ErrNoRecurrence
	}
	if at.IsZero() {
		return Event{}, Event{}, fmt.Errorf("%w: split point is zero", ErrInvalidEventTime)
	}
	atKey := e.matchKey(at)
	if e.matchKey(at) != e.matchKey(master.Start) && at.Instant(e.loc).Before(master.Start.Instant(e.loc)) {
		return Event{}, Event{}, ErrSplitAtStart // before DTSTART: there is nothing earlier to keep
	}
	if atKey == e.matchKey(master.Start) {
		return Event{}, Event{}, ErrSplitAtStart
	}

	// Find at among the rule's instances (by their wall-clock fields, so an
	// instance in a spring-forward gap is still found) or the RDATEs.
	atWall := at.Wall()
	if at.kind == KindInstant && e.ev.Start.kind == KindInstant {
		atWall = wallOf(at.t.In(e.zone)) // the master's zone, whatever zone at is in
	}
	dt := e.ev.Start.Wall()
	raw, err := e.ruleWalls(dt, atWall)
	if err != nil {
		return Event{}, Event{}, err
	}
	var (
		ruleWall time.Time
		isRule   bool
		atEt     EventTime // the instance, as it is generated
	)
	for _, w := range raw {
		if s := e.mapWall(w); e.matchKey(s) == atKey {
			ruleWall, isRule, atEt = w, true, s
		}
	}
	from := ruleWall // the first rule instance that goes to the tail
	if !isRule {
		for _, r := range master.RDates {
			if !r.IsZero() && e.matchKey(r) == atKey {
				atEt = r
			}
		}
		if atEt.IsZero() {
			return Event{}, Event{}, fmt.Errorf("%w: %s", ErrNotInstance, RecurrenceKey(at))
		}
		from = atWall
	}

	// The tail's DTSTART is the first rule instance at or after the split
	// point whose wall-clock time exists. Instances before it that are not
	// rule instances with an existing wall time (an RDATE the rule does not
	// generate, or a time in a spring-forward gap) are carried as RDATEs, so
	// the tail's rule keeps the master's wall clock and its COUNT lines up.
	var carried []EventTime
	var found time.Time
	idx := 0    // rule instances before found
	before := 0 // rule instances before the split point
	err = e.rule.iterate(dt, func(w time.Time) bool {
		s := e.mapWall(w)
		if !w.Equal(dt) && !e.allowedByUntil(s) {
			return false
		}
		if w.Before(from) {
			before++
			idx++
			return true
		}
		if e.exists(s, w) {
			found = w
			return false
		}
		carried = append(carried, s)
		idx++
		return true
	})
	if err != nil {
		return Event{}, Event{}, err
	}

	head, tail = master, master
	switch {
	case found.IsZero() && e.rule.count > 0:
		head.RRule = e.rule.format(before, "") // no rule instance is left: never extend the rule
	case !e.allowedByUntil(atEt):
		head.RRule = e.rule.format(0, e.rule.until.value()) // UNTIL is already before at
	default:
		head.RRule = e.rule.format(0, e.untilBefore(atEt))
	}
	head.RDates, tail.RDates = e.partition(master.RDates, atEt)
	head.ExDates, tail.ExDates = e.partition(master.ExDates, atEt)
	for _, c := range carried {
		if !slices.ContainsFunc(tail.RDates, func(r EventTime) bool { return e.matchKey(r) == e.matchKey(c) }) {
			tail.RDates = append(tail.RDates, c)
		}
	}
	switch {
	case found.IsZero():
		// No rule instance is left: the tail is the split instance and the
		// RDATEs, without a rule.
		tail.Start, tail.RRule = atEt, ""
		tail.RDates = slices.DeleteFunc(tail.RDates, func(r EventTime) bool { return e.matchKey(r) == atKey })
	case e.rule.count > 0:
		tail.Start = e.mapWall(found)
		tail.RRule = e.rule.format(e.rule.count-idx, "")
	default:
		tail.Start = e.mapWall(found)
		tail.RRule = e.rule.format(0, e.rule.until.value())
	}
	if master.End.IsZero() {
		tail.End = EventTime{}
	} else {
		tail.End = e.endOf(tail.Start)
	}
	return head, tail, nil
}

// exists reports whether the wall-clock time w, resolved as s, is a real
// local time (not in a spring-forward gap).
func (e *engine) exists(s EventTime, w time.Time) bool {
	return s.kind != KindInstant || wallOf(s.t.In(e.zone)).Equal(w)
}

// partition divides times into those before the split instant and the rest.
func (e *engine) partition(times []EventTime, split EventTime) (before, after []EventTime) {
	for _, t := range times {
		if t.IsZero() {
			continue
		}
		var isBefore bool
		if t.IsDate() || split.IsDate() {
			isBefore = t.Wall().Truncate(24 * time.Hour).Before(split.Wall().Truncate(24 * time.Hour))
		} else {
			isBefore = t.Instant(e.loc).Before(split.Instant(e.loc))
		}
		if isBefore {
			before = append(before, t)
		} else {
			after = append(after, t)
		}
	}
	return before, after
}

// untilBefore returns the UNTIL value that ends the series just before the
// instance starting at s.
func (e *engine) untilBefore(s EventTime) string {
	switch s.kind {
	case KindDate:
		return s.t.AddDate(0, 0, -1).Format(layoutDate)
	case KindFloating:
		return s.t.Add(-time.Second).Format(layoutFloating)
	default:
		return s.t.UTC().Add(-time.Second).Format(layoutUTC)
	}
}

// value renders u as an UNTIL value, or "" when unset.
func (u until) value() string {
	switch {
	case !u.set:
		return ""
	case u.date:
		return u.t.Format(layoutDate)
	case u.utc:
		return u.t.Format(layoutUTC)
	default:
		return u.t.Format(layoutFloating)
	}
}
