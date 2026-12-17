---
title: VTIMEZONE
weight: 20
summary: "Generate a VTIMEZONE component from Go's zone database and embed it in a calendar object."
---

`ical.VTimezone(loc, from, to)` returns a go-ical component for `loc`, so a
calendar object that uses `TZID=<zone>` is self-contained for clients that do
not know the zone name.

```go
vtz, err := ical.VTimezone(loc, eventStart.AddDate(0, -1, 0), lastInstance.AddDate(0, 1, 0))
if err != nil {
    return err // wraps ical.ErrInvalidRange
}
cal.Children = append(cal.Children, vtz) // cal is a *goical.Calendar
```

## What is generated

- `TZID` is the location name, for example `Europe/Berlin`.
- One observance (`STANDARD` or `DAYLIGHT`) for the state at `from`, with
  equal `TZOFFSETFROM` and `TZOFFSETTO`, and one for every change in the
  range, with its `TZNAME`.
- The changes are found in the zone database by sampling every few days and
  bisecting to the second, so historic and irregular zones are exact.
- Changes that repeat in consecutive years on the same local time and the same
  nth or last weekday of a month become one observance with
  `RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU;UNTIL=...Z`. The UNTIL is the last
  change in the range; the rule is not meant to be read past `to`.
- Anything that does not repeat that way (a one-off change, a zone that
  dropped DST) gets observances of its own.
- A zone without changes has a single observance.

DTSTART of an observance is the local time of the change in the offset it
changes from, as RFC 5545 requires. Go marks the winter time of a zone with
negative DST (such as `Europe/Dublin` and `Africa/Casablanca`) as daylight
time, so the component labels winter as `DAYLIGHT` and summer (IST) as
`STANDARD`. The offsets are correct and the output is valid, but some clients
show those labels.

Pick `from` before the earliest time in the calendar object and `to` after
the last one a client may show. Encode the component with go-ical's encoder.
