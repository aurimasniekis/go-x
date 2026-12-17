package ical

import (
	"errors"
	"fmt"
	"time"
)

// ErrInvalidEventTime is returned (wrapped) when an event time value cannot
// be parsed or an [EventTime] is missing where one is required.
var ErrInvalidEventTime = errors.New("ical: invalid event time")

// Kind says which of the three iCalendar time forms an [EventTime] holds.
type Kind uint8

const (
	// KindInvalid is the kind of the zero [EventTime].
	KindInvalid Kind = iota
	// KindDate is a calendar date without a time of day (VALUE=DATE, an
	// all-day event).
	KindDate
	// KindFloating is a date-time that is not bound to a zone: it means the
	// same wall-clock time wherever the calendar is read.
	KindFloating
	// KindInstant is a date-time bound to a zone (a TZID, or UTC).
	KindInstant
)

// String returns the lowercase name of k: "invalid", "date", "floating" or
// "instant".
func (k Kind) String() string {
	switch k {
	case KindDate:
		return "date"
	case KindFloating:
		return "floating"
	case KindInstant:
		return "instant"
	default:
		return "invalid"
	}
}

const (
	layoutDate     = "20060102"
	layoutFloating = "20060102T150405"
	layoutUTC      = "20060102T150405Z"
)

// EventTime is a normalized iCalendar time value: a date (all-day), a
// floating date-time or an instant with an IANA zone.
//
// Dates and floating times are stored as their wall-clock fields; an instant
// keeps the [time.Location] it was created with so that its wall-clock time
// can be preserved when a series repeats. EventTime values are immutable and
// safe for concurrent use. Do not compare them with ==; use
// [EventTime.Equal].
type EventTime struct {
	kind Kind
	t    time.Time // date and floating: wall fields in UTC; instant: the instant
}

// NewDate returns the all-day EventTime for the given calendar date.
func NewDate(year int, month time.Month, day int) EventTime {
	return EventTime{kind: KindDate, t: time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

// NewFloating returns a floating EventTime with the given wall-clock fields.
func NewFloating(year int, month time.Month, day, hour, minute, second int) EventTime {
	return EventTime{kind: KindFloating, t: time.Date(year, month, day, hour, minute, second, 0, time.UTC)}
}

// NewInstant returns an instant EventTime. Its zone is t's location; pass a
// time in an IANA location (or UTC) so the zone can be written as a TZID. A
// nil location is treated as UTC and sub-second precision is dropped.
func NewInstant(t time.Time) EventTime {
	if t.IsZero() {
		return EventTime{}
	}
	if t.Location() == nil {
		t = t.UTC()
	}
	return EventTime{kind: KindInstant, t: t.Truncate(time.Second)}
}

// Kind returns the form of e.
func (e EventTime) Kind() Kind { return e.kind }

// IsZero reports whether e is the zero (invalid) EventTime.
func (e EventTime) IsZero() bool { return e.kind == KindInvalid }

// IsDate reports whether e is an all-day date.
func (e EventTime) IsDate() bool { return e.kind == KindDate }

// IsFloating reports whether e is a floating date-time.
func (e EventTime) IsFloating() bool { return e.kind == KindFloating }

// Location returns the zone of an instant, or nil for dates, floating times
// and the zero EventTime.
func (e EventTime) Location() *time.Location {
	if e.kind != KindInstant {
		return nil
	}
	return e.t.Location()
}

// Wall returns the wall-clock fields of e carried in a UTC [time.Time]: the
// date at midnight for a date, the fields as written for a floating time, and
// the local fields in its own zone for an instant. The result is for field
// arithmetic only; it is not an instant. It is the zero time for the zero
// EventTime.
func (e EventTime) Wall() time.Time {
	switch e.kind {
	case KindInstant:
		return wallOf(e.t)
	case KindInvalid:
		return time.Time{}
	default:
		return e.t
	}
}

// Instant resolves e to a point in time. An instant is returned as is. A
// floating time and a date (at 00:00) are interpreted in def, where a nil def
// means UTC. A wall-clock time that does not exist in def (a daylight-saving
// gap) uses the offset before the gap, and one that happens twice resolves to
// its first occurrence, as RFC 5545 section 3.3.5 prescribes. The zero
// EventTime returns the zero time.
func (e EventTime) Instant(def *time.Location) time.Time {
	switch e.kind {
	case KindInstant:
		return e.t
	case KindInvalid:
		return time.Time{}
	case KindDate, KindFloating:
		if def == nil {
			def = time.UTC
		}
		return resolve(def, e.t)
	default:
		return time.Time{}
	}
}

// Equal reports whether e and o denote the same moment. Floating times and
// dates are resolved in def (nil means UTC). Two dates are equal when they
// are the same calendar date; a date never equals a date-time.
func (e EventTime) Equal(o EventTime, def *time.Location) bool {
	if e.kind == KindInvalid || o.kind == KindInvalid {
		return e.kind == o.kind
	}
	if e.kind == KindDate || o.kind == KindDate {
		return e.kind == o.kind && e.t.Equal(o.t)
	}
	return e.Instant(def).Equal(o.Instant(def))
}

// Value returns the iCalendar value text of e: "20060102" for a date,
// "20060102T150405" for a floating time or a zoned instant (local fields) and
// "20060102T150405Z" for an instant in UTC. Together with [EventTime.TZID] it
// is what a DTSTART-like property carries.
func (e EventTime) Value() string {
	switch e.kind {
	case KindDate:
		return e.t.Format(layoutDate)
	case KindFloating:
		return e.t.Format(layoutFloating)
	case KindInstant:
		if e.isUTC() {
			return e.t.UTC().Format(layoutUTC)
		}
		return e.t.Format(layoutFloating)
	default:
		return ""
	}
}

// TZID returns the zone name for the TZID parameter, which is empty for
// dates, floating times and UTC instants.
func (e EventTime) TZID() string {
	if e.kind != KindInstant || e.isUTC() {
		return ""
	}
	return e.t.Location().String()
}

// String returns [EventTime.Value], prefixed with "TZID=<zone>:" for a zoned
// instant.
func (e EventTime) String() string {
	if tz := e.TZID(); tz != "" {
		return "TZID=" + tz + ":" + e.Value()
	}
	return e.Value()
}

func (e EventTime) isUTC() bool {
	n := e.t.Location().String()
	return n == "UTC" || n == ""
}

// ParseEventTime parses an iCalendar date or date-time value. With a
// "20060102" value the result is a date. With a trailing Z it is a UTC
// instant (a TZID is ignored). Otherwise it is an instant in the zone named
// by tzid, or a floating time when tzid is empty. Zone names are loaded with
// [time.LoadLocation]. Errors wrap [ErrInvalidEventTime].
func ParseEventTime(value, tzid string) (EventTime, error) {
	var loc *time.Location
	if tzid != "" && len(value) != len(layoutDate) && !hasZ(value) {
		l, err := time.LoadLocation(tzid)
		if err != nil {
			return EventTime{}, fmt.Errorf("%w: zone %q: %w", ErrInvalidEventTime, tzid, err)
		}
		loc = l
	}
	return ParseEventTimeIn(value, loc)
}

// ParseEventTimeIn is like [ParseEventTime] with an already loaded zone. A
// nil loc makes a zone-less date-time floating; a loc is ignored for dates and
// for values ending in Z.
func ParseEventTimeIn(value string, loc *time.Location) (EventTime, error) {
	switch {
	case len(value) == len(layoutDate):
		t, err := time.Parse(layoutDate, value)
		if err != nil {
			return EventTime{}, fmt.Errorf("%w: %q: %w", ErrInvalidEventTime, value, err)
		}
		return EventTime{kind: KindDate, t: t}, nil
	case hasZ(value):
		t, err := time.Parse(layoutUTC, value)
		if err != nil {
			return EventTime{}, fmt.Errorf("%w: %q: %w", ErrInvalidEventTime, value, err)
		}
		return EventTime{kind: KindInstant, t: t.UTC()}, nil
	}
	t, err := time.Parse(layoutFloating, value)
	if err != nil {
		return EventTime{}, fmt.Errorf("%w: %q: %w", ErrInvalidEventTime, value, err)
	}
	if loc == nil {
		return EventTime{kind: KindFloating, t: t}, nil
	}
	return EventTime{kind: KindInstant, t: resolve(loc, t).In(loc)}, nil
}

func hasZ(v string) bool {
	return len(v) == len(layoutUTC) && (v[len(v)-1] == 'Z' || v[len(v)-1] == 'z')
}

// RecurrenceKey returns the canonical identifier of a recurrence instance for
// its original start (the RECURRENCE-ID value): "20060102" for a date,
// "20060102T150405Z" (in UTC) for an instant, whatever its zone, and the
// zone-less "20060102T150405" for a floating time. The zero EventTime yields
// an empty string. Keys are stable across zones and sort chronologically
// within one kind.
func RecurrenceKey(e EventTime) string {
	switch e.kind {
	case KindDate:
		return e.t.Format(layoutDate)
	case KindFloating:
		return e.t.Format(layoutFloating)
	case KindInstant:
		return e.t.UTC().Format(layoutUTC)
	case KindInvalid:
		return ""
	default:
		return ""
	}
}

// ParseRecurrenceKey is the inverse of [RecurrenceKey]: it returns a date, a
// floating time or a UTC instant. Errors wrap [ErrInvalidEventTime].
func ParseRecurrenceKey(key string) (EventTime, error) {
	if key == "" {
		return EventTime{}, fmt.Errorf("%w: empty recurrence key", ErrInvalidEventTime)
	}
	return ParseEventTimeIn(key, nil)
}

// wallOf returns t's wall-clock fields (to the second) as a UTC time.
func wallOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

func offsetAt(loc *time.Location, unix int64) int {
	_, off := time.Unix(unix, 0).In(loc).Zone()
	return off
}

// resolve maps a wall-clock time n (carried in UTC) to an instant in loc
// following RFC 5545: a time that happens twice resolves to its first
// occurrence, and a time that does not exist uses the offset in effect before
// the gap (so 02:30 in a spring-forward gap becomes 03:30).
func resolve(loc *time.Location, n time.Time) time.Time {
	u := n.Unix()
	const day = 24 * 60 * 60
	before, after := offsetAt(loc, u-day), offsetAt(loc, u+day)
	c1, c2 := u-int64(before), u-int64(after)
	ok1 := offsetAt(loc, c1) == before
	ok2 := offsetAt(loc, c2) == after
	switch {
	case ok1 && ok2:
		return time.Unix(min(c1, c2), 0).In(loc)
	case ok2:
		return time.Unix(c2, 0).In(loc)
	default: // ok1, or a gap: the offset before the gap
		return time.Unix(c1, 0).In(loc)
	}
}
