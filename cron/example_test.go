package cron_test

import (
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/cron"
)

// Parse reads a cron expression in a zone; Upcoming previews the next runs.
func ExampleParse() {
	s, err := cron.Parse("30 9 * * MON-FRI", "Europe/Vilnius")
	if err != nil {
		fmt.Println(err)
		return
	}
	from := time.Date(2024, 3, 8, 12, 0, 0, 0, time.UTC) // a Friday
	for _, t := range s.Upcoming(from, 3) {
		fmt.Println(t.Format(time.RFC3339), t.Weekday())
	}
	// Output:
	// 2024-03-11T09:30:00+02:00 Monday
	// 2024-03-12T09:30:00+02:00 Tuesday
	// 2024-03-13T09:30:00+02:00 Wednesday
}

// Parse reports invalid expressions with an error that wraps ErrInvalidSpec.
func ExampleParse_invalid() {
	_, err := cron.Parse("61 * * * *", "UTC")
	fmt.Println(errors.Is(err, cron.ErrInvalidSpec))
	// Output: true
}

// A wall-clock time that does not exist on a spring-forward night fires at
// the first instant after the gap.
func ExampleSchedule_Next_springForward() {
	s, _ := cron.Parse("30 2 * * *", "America/New_York")
	from := time.Date(2024, 3, 9, 12, 0, 0, 0, time.UTC)
	for range 2 {
		from = s.Next(from)
		fmt.Println(from.Format(time.RFC3339))
	}
	// Output:
	// 2024-03-10T03:00:00-04:00
	// 2024-03-11T02:30:00-04:00
}

// A wall-clock time that happens twice on a fall-back night fires once, at
// its first occurrence.
func ExampleSchedule_Next_fallBack() {
	s, _ := cron.Parse("30 1 * * *", "America/New_York")
	from := time.Date(2024, 11, 2, 12, 0, 0, 0, time.UTC)
	for range 2 {
		from = s.Next(from)
		fmt.Println(from.Format(time.RFC3339))
	}
	// Output:
	// 2024-11-03T01:30:00-04:00
	// 2024-11-04T01:30:00-05:00
}

// Every counts elapsed time from an anchor, so it ignores DST.
func ExampleEvery() {
	anchor := time.Date(2024, 3, 9, 9, 0, 0, 0, time.UTC)
	s, err := cron.Every(6*time.Hour, anchor, "UTC")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, t := range s.Upcoming(anchor.Add(time.Minute), 3) {
		fmt.Println(t.Format(time.RFC3339))
	}
	// Output:
	// 2024-03-09T15:00:00Z
	// 2024-03-09T21:00:00Z
	// 2024-03-10T03:00:00Z
}

// Missed returns the occurrences a policy wants run after downtime.
func ExampleMissed() {
	s, _ := cron.Parse("0 * * * *", "UTC")
	last := time.Date(2024, 1, 1, 10, 0, 0, 0, time.UTC)
	now := time.Date(2024, 1, 1, 13, 30, 0, 0, time.UTC)
	for _, p := range []cron.Policy{cron.Skip, cron.Once, cron.CatchUp(2)} {
		var hours []int
		for _, t := range cron.Missed(p, last, now, s) {
			hours = append(hours, t.Hour())
		}
		fmt.Println(p, hours)
	}
	// Output:
	// skip []
	// once [13]
	// catch_up(2) [12 13]
}
