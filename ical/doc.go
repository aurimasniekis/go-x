// Package ical provides the time logic a calendar service needs on top of
// iCalendar (RFC 5545): event times, recurrence expansion, this-and-future
// series splits and VTIMEZONE generation.
//
// The package does not parse or write whole calendar objects. It works on
// small values that map to iCalendar properties, and returns
// [github.com/emersion/go-ical] components where it has to produce one.
//
// # Event times
//
// An [EventTime] is one of three things, matching the three forms a DTSTART,
// DTEND, RDATE, EXDATE or RECURRENCE-ID value can take: a date (all-day), a
// floating date-time without a zone, or an instant in an IANA zone. Use
// [NewDate], [NewFloating], [NewInstant], [ParseEventTime] or
// [ParseEventTimeIn] to build one, and [EventTime.Instant] to resolve it to a
// [time.Time]. [RecurrenceKey] and [ParseRecurrenceKey] turn an event time
// into the canonical string identifier of a recurrence instance.
//
// # Recurrence
//
// [Expand] lists the occurrences of a recurring [Event] that overlap a time
// window, applying RDATE, EXDATE and detached [Override] instances.
// Occurrences keep their wall-clock time across daylight-saving changes.
// [SplitRecurrence] implements "this and future" edits: it ends the original
// series before an occurrence and starts a new one there.
//
// # Time zones
//
// [VTimezone] generates a VTIMEZONE component from Go's zone database, so a
// calendar object can be self-contained. [SetText] is a drop-in for
// go-ical's Props.SetText that leaves out the VALUE=TEXT parameter go-ical
// adds to properties that are not text (SEQUENCE, TZOFFSETFROM, TZOFFSETTO),
// which some servers reject.
//
// # Concurrency and zero values
//
// All types are plain values and all functions are safe for concurrent use.
// The zero [EventTime] is invalid ([EventTime.IsZero] reports true); the zero
// [Event] has no start and is rejected by [Expand] and [SplitRecurrence].
// Nothing in the package reads the clock.
package ical
