package ical_test

import (
	"testing"
	"time"
	_ "time/tzdata" // fallback when the host has no zoneinfo; LoadLocation prefers the host's data

	"github.com/aurimasniekis/go-x/ical"
)

func zone(tb testing.TB, name string) *time.Location {
	tb.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		tb.Fatalf("LoadLocation(%q): %v", name, err)
	}
	return loc
}

// at returns the instant EventTime for local wall-clock fields in loc.
func at(loc *time.Location, y int, m time.Month, d, h, mi int) ical.EventTime {
	return ical.NewInstant(time.Date(y, m, d, h, mi, 0, 0, loc))
}

func starts(tb testing.TB, occ []ical.Occurrence, loc *time.Location) []string {
	tb.Helper()
	out := make([]string, len(occ))
	for i, o := range occ {
		out[i] = o.Start.Instant(loc).In(loc).Format("2006-01-02 15:04 -0700")
	}
	return out
}

func utc(y int, m time.Month, d, h, mi int) time.Time {
	return time.Date(y, m, d, h, mi, 0, 0, time.UTC)
}
