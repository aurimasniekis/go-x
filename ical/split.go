package ical

import (
	"errors"
	"fmt"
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
// or the previous day for an all-day series. The tail starts at at with the
// same rule. When the rule had a COUNT, the tail keeps what remains of it,
// that is COUNT minus the instances before at; an UNTIL is kept as is. The
// tail has the master's length. RDATEs and EXDATEs are divided between the
// two series by their start. Overrides are not part of an Event: assign the
// ones whose RecurrenceID is at or after at to the tail, the others to the
// head. Edits that apply to the tail (a new title, a new start time) are made
// by the caller on the returned tail.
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
	if atKey == e.matchKey(master.Start) {
		return Event{}, Event{}, ErrSplitAtStart
	}

	// Count the rule instances before at, and make sure at is one.
	atWall := at.Wall()
	if at.kind == KindInstant && e.ev.Start.kind == KindInstant {
		atWall = wallOf(at.t.In(e.zone)) // the master's zone, whatever zone at is in
	}
	got, err := e.starts(e.ev.Start.Wall(), atWall)
	if err != nil {
		return Event{}, Event{}, err
	}
	before, found := 0, false
	for _, s := range got {
		if e.matchKey(s) == atKey {
			found = true
		} else if s.Wall().Before(atWall) {
			before++
		}
	}
	if !found {
		for _, r := range master.RDates {
			if !r.IsZero() && e.matchKey(r) == atKey {
				found = true
			}
		}
	}
	if !found {
		return Event{}, Event{}, fmt.Errorf("%w: %s", ErrNotInstance, RecurrenceKey(at))
	}

	head, tail = master, master
	tail.Start = e.mapWall(atWall)
	tail.End = e.endOf(tail.Start)
	if master.End.IsZero() {
		tail.End = EventTime{}
	}
	if e.rule.count > 0 {
		left := e.rule.count - before
		if left < 1 {
			return Event{}, Event{}, fmt.Errorf("%w: %s", ErrNotInstance, RecurrenceKey(at))
		}
		tail.RRule = e.rule.format(left, "")
	} else {
		tail.RRule = e.rule.format(0, e.rule.until.value())
	}
	head.RRule = e.rule.format(0, e.untilBefore(tail.Start))
	head.RDates, tail.RDates = e.partition(master.RDates, tail.Start)
	head.ExDates, tail.ExDates = e.partition(master.ExDates, tail.Start)
	return head, tail, nil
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
