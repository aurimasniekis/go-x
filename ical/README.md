# ical

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/ical.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/ical)

Calendar event times, RRULE expansion across DST, this-and-future splits and VTIMEZONE generation for iCalendar (RFC 5545).

The module covers the time logic a calendar server or client needs and does
not parse whole calendar objects. It builds on
[`teambition/rrule-go`](https://github.com/teambition/rrule-go) for the rule
engine and [`emersion/go-ical`](https://github.com/emersion/go-ical) for the
VTIMEZONE component it returns (both MIT licensed).

## Install

```sh
go get github.com/aurimasniekis/go-x/ical@latest
```

## Usage

```go
// Times: a date (all-day), a floating time or an instant in a zone.
start, err := ical.ParseEventTime("20240308T093000", "America/New_York")
key := ical.RecurrenceKey(start) // "20240308T143000Z"; dates are "20240308"

master := ical.Event{Start: start, RRule: "FREQ=DAILY;COUNT=10"}

// Occurrences in a window, keeping 09:30 local time across DST changes.
occ, err := ical.Expand(master, overrides, from, to, loc)

// "This and future": the head ends with UNTIL, the tail keeps the rest of COUNT.
head, tail, err := ical.SplitRecurrence(master, occ[3].RecurrenceID, loc)

// A VTIMEZONE for a zone, to embed in a calendar object (go-ical component).
vtz, err := ical.VTimezone(loc, from, to)
```

Choices: a generated local time inside a spring-forward gap is kept and
shifted after the gap (RFC 5545 section 3.3.10 says to ignore it, most clients
keep it), an ambiguous one is the first occurrence,
DTSTART is always the first instance and counts towards COUNT, and the length
of a timed instance is the master's exact duration.

## Guides

- [Recurrence expansion](docs/recurrence.md): windows, DST, overrides, EXDATE, this-and-future splits.
- [VTIMEZONE](docs/vtimezone.md): what is generated and how to embed it.
- [Server interoperability](docs/interop.md): the `VALUE=TEXT` workaround for Radicale and the unquoted `getetag` of go-webdav.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
