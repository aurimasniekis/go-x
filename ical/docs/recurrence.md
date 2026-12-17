---
title: Recurrence expansion
weight: 10
summary: "Expand a series in a window, apply overrides and EXDATEs, and split it for this-and-future edits."
---

`ical.Expand` turns a master [`Event`](../expand.go) into the
occurrences that overlap a time window. It does not read calendar objects:
fill an `Event` from DTSTART, DTEND (or DTSTART plus DURATION), RRULE, RDATE
and EXDATE, and `Override` values from the detached VEVENTs that carry a
RECURRENCE-ID.

## Event times

An [`EventTime`](../eventtime.go) is a date, a floating date-time or an instant
with a zone. `ParseEventTime(value, tzid)` builds one from a property value
and its TZID parameter. Identify an instance with `RecurrenceKey`:
`20240308` for a date, `20240308T143000Z` for an instant (always UTC, so the
zone a client wrote does not matter) and `20240308T093000` for a floating
time. `ParseRecurrenceKey` reverses it.

## Wall-clock time across DST

The rule runs on wall-clock fields and each result is placed in the zone of
DTSTART, so a 09:30 meeting stays at 09:30 when the clocks change and only its
UTC time moves. Two edge cases follow RFC 5545 section 3.3.5:

| Local time | Result |
| ---------- | ------ |
| Does not exist (spring forward), for example 02:30 | The offset before the gap is used: 03:30 after the change. |
| Happens twice (fall back), for example 01:30 | The first occurrence. |

All-day series stay on their dates whatever the zone. A timed instance lasts
the master's exact duration; an all-day instance spans the same number of
dates. Sub-day frequencies (`HOURLY`, `MINUTELY`) also step through wall-clock
time.

## Window, COUNT and UNTIL

`Expand(master, overrides, from, to, loc)` returns instances that start before
`to` and end after `from`; a zero-length instance counts when it starts in
`[from, to)`. `loc` places floating times and dates (nil means UTC). A rule
with neither COUNT nor UNTIL is only expanded as far as `to`.

- DTSTART is always the first instance and counts towards COUNT, even when the
  rule would not generate it (a weekly `BYDAY=WE` series that starts on a
  Monday).
- COUNT counts instances before EXDATE removes any.
- UNTIL is inclusive. A UTC UNTIL is compared as an instant, a floating one as
  wall-clock time, and a date-only UNTIL covers the whole day. An UNTIL before
  DTSTART still leaves DTSTART.
- COUNT together with UNTIL is rejected with `ErrInvalidRule`.

## Overrides and EXDATE

An `Override` replaces the instance with the same `RecurrenceID` (compared by
instant, or by date for all-day values). A zero `Start` keeps the original
start, a zero `End` keeps the original length, and `Canceled` removes the
instance. The `Occurrence` keeps the original `RecurrenceID` and points to the
override it used.

An override that matches no generated instance in the window is returned if
its own times overlap the window, so an instance moved into the window is
found. EXDATE removes an instance even when an override exists for it. An
all-day EXDATE also removes a timed instance that starts on that date.

## This and future

`SplitRecurrence(master, at, loc)` returns a head and a tail. The head keeps
the start and replaces COUNT with an UNTIL one second before `at` (the
previous date for an all-day series). The tail starts at `at`; a COUNT becomes
what remains (original COUNT minus the instances before `at`) and an UNTIL is
kept. RDATEs and EXDATEs go to the series they fall in. Assign the overrides
whose RecurrenceID is at or after `at` to the tail yourself, and give the tail
a new UID.

`at` must be an instance of the series and not its first one, or the call
returns `ErrNotInstance` or `ErrSplitAtStart`.
