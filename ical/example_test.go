package ical_test

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	goical "github.com/emersion/go-ical"

	"github.com/aurimasniekis/go-x/ical"
)

// An EventTime is a date, a floating time or an instant in a zone. Parse one
// from a property value and its TZID parameter, then resolve it to an instant.
func ExampleParseEventTime() {
	et, err := ical.ParseEventTime("20240310T093000", "America/New_York")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(et.Kind(), et.TZID(), et.Value())
	fmt.Println(et.Instant(nil).UTC().Format(time.RFC3339))
	// Output:
	// instant America/New_York 20240310T093000
	// 2024-03-10T13:30:00Z
}

// A floating time or a date has no zone of its own; Instant places it in the
// zone you pass. A local time that does not exist uses the offset before the
// gap, as RFC 5545 prescribes.
func ExampleEventTime_Instant() {
	ny, _ := time.LoadLocation("America/New_York")
	gap := ical.NewFloating(2024, 3, 10, 2, 30, 0) // skipped on this night
	fmt.Println(gap.Instant(ny).Format(time.RFC3339))
	allDay := ical.NewDate(2024, 3, 10)
	fmt.Println(allDay.Instant(ny).Format(time.RFC3339))
	// Output:
	// 2024-03-10T03:30:00-04:00
	// 2024-03-10T00:00:00-05:00
}

// RecurrenceKey is the canonical identifier of a recurrence instance: the
// same instance has the same key whatever zone it is written in.
func ExampleRecurrenceKey() {
	ny, _ := time.LoadLocation("America/New_York")
	fmt.Println(ical.RecurrenceKey(ical.NewDate(2024, 3, 10)))
	fmt.Println(ical.RecurrenceKey(ical.NewInstant(time.Date(2024, 3, 10, 9, 30, 0, 0, ny))))

	et, _ := ical.ParseRecurrenceKey("20240310T133000Z")
	fmt.Println(et.Kind(), et.Value())
	// Output:
	// 20240310
	// 20240310T133000Z
	// instant 20240310T133000Z
}

// Expand lists the instances of a series in a window. A 09:30 daily meeting
// stays at 09:30 local time across the March DST change; one instance is
// excluded and one is moved by an override.
func ExampleExpand() {
	ny, _ := time.LoadLocation("America/New_York")
	start := ical.NewInstant(time.Date(2024, 3, 8, 9, 30, 0, 0, ny))
	master := ical.Event{
		Start:   start,
		End:     ical.NewInstant(time.Date(2024, 3, 8, 10, 30, 0, 0, ny)),
		RRule:   "FREQ=DAILY;COUNT=5",
		ExDates: []ical.EventTime{ical.NewInstant(time.Date(2024, 3, 9, 9, 30, 0, 0, ny))},
	}
	overrides := []ical.Override{{
		RecurrenceID: ical.NewInstant(time.Date(2024, 3, 11, 9, 30, 0, 0, ny)),
		Start:        ical.NewInstant(time.Date(2024, 3, 11, 15, 0, 0, 0, ny)),
	}}
	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC)

	occ, err := ical.Expand(master, overrides, from, to, ny)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, o := range occ {
		fmt.Println(o.Start.Instant(ny).Format("2006-01-02 15:04 MST"), ical.RecurrenceKey(o.RecurrenceID))
	}
	// Output:
	// 2024-03-08 09:30 EST 20240308T143000Z
	// 2024-03-10 09:30 EDT 20240310T133000Z
	// 2024-03-11 15:00 EDT 20240311T133000Z
	// 2024-03-12 09:30 EDT 20240312T133000Z
}

// All-day series stay on their dates; UNTIL is inclusive.
func ExampleExpand_allDay() {
	master := ical.Event{
		Start: ical.NewDate(2024, 12, 30),
		RRule: "FREQ=DAILY;UNTIL=20250101",
	}
	occ, _ := ical.Expand(master, nil,
		time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), time.UTC)
	for _, o := range occ {
		fmt.Println(o.Start.Value(), "-", o.End.Value())
	}
	// Output:
	// 20241230 - 20241231
	// 20241231 - 20250101
	// 20250101 - 20250102
}

// SplitRecurrence implements "this and future": the head ends just before the
// chosen instance and the tail starts there with what remains of COUNT.
func ExampleSplitRecurrence() {
	ny, _ := time.LoadLocation("America/New_York")
	master := ical.Event{
		Start: ical.NewInstant(time.Date(2024, 3, 4, 9, 0, 0, 0, ny)),
		RRule: "FREQ=DAILY;COUNT=10",
	}
	split := ical.NewInstant(time.Date(2024, 3, 8, 9, 0, 0, 0, ny))
	head, tail, err := ical.SplitRecurrence(master, split, ny)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("head:", head.RRule)
	fmt.Println("tail:", tail.Start.Value(), tail.RRule)
	// Output:
	// head: FREQ=DAILY;UNTIL=20240308T135959Z
	// tail: 20240308T090000 FREQ=DAILY;COUNT=6
}

// VTimezone describes a zone from Go's zone database, so a calendar object
// can be self-contained. Repeating transitions become one yearly rule.
func ExampleVTimezone() {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	vtz, err := ical.VTimezone(berlin,
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		fmt.Println(err)
		return
	}
	cal := goical.NewCalendar()
	cal.Props.SetText(goical.PropVersion, "2.0")
	cal.Props.SetText(goical.PropProductID, "-//example//EN")
	cal.Children = append(cal.Children, vtz)

	var buf bytes.Buffer
	if err := goical.NewEncoder(&buf).Encode(cal); err != nil {
		fmt.Println(err)
		return
	}
	for line := range strings.Lines(strings.ReplaceAll(buf.String(), "\r\n", "\n")) {
		if strings.HasPrefix(line, "RRULE") || strings.HasPrefix(line, "TZID") {
			fmt.Print(line)
		}
	}
	// Output:
	// TZID:Europe/Berlin
	// RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU;UNTIL=20250330T010000Z
	// RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU;UNTIL=20251026T010000Z
}

// SetText replaces go-ical's Props.SetText where the property is not text:
// no VALUE=TEXT parameter is added to SEQUENCE or TZOFFSET*, which some
// servers reject.
func ExampleSetText() {
	props := goical.Props{}
	ical.SetText(props, goical.PropSequence, "2")
	p := props.Get(goical.PropSequence)
	fmt.Println(p.Value, len(p.Params))
	// Output: 2 0
}
