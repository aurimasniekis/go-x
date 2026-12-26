package ical_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ical"
)

func TestExpandFiniteSubDailyRulesInOldWindows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		start time.Time
		rule  string
		want  int
	}{
		{"SECONDLY COUNT", utc(2025, 10, 1, 0, 0), "FREQ=SECONDLY;COUNT=10", 0},
		{"MINUTELY COUNT", utc(2010, 1, 1, 0, 0), "FREQ=MINUTELY;COUNT=5", 0},
		{"MINUTELY past UNTIL", utc(2010, 1, 1, 0, 0), "FREQ=MINUTELY;UNTIL=20100101T001000Z", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			master := ical.Event{Start: ical.NewInstant(tt.start), RRule: tt.rule}
			occ, err := ical.Expand(master, nil, utc(2026, 1, 1, 0, 0), utc(2026, 2, 1, 0, 0), time.UTC)
			if err != nil || len(occ) != tt.want {
				t.Errorf("occ = %d, err = %v", len(occ), err)
			}
			// ...and the instances are all still there in their own window.
			occ, err = ical.Expand(master, nil, tt.start, tt.start.Add(time.Hour), time.UTC)
			if err != nil || len(occ) == 0 {
				t.Errorf("own window: occ = %d, err = %v", len(occ), err)
			}
		})
	}
	_, err := ical.Expand(ical.Event{Start: ical.NewInstant(utc(2025, 10, 1, 0, 0)), RRule: "FREQ=SECONDLY"}, nil, utc(2026, 1, 1, 0, 0), utc(2026, 1, 2, 0, 0), time.UTC)
	if !errors.Is(err, ical.ErrTooManyInstances) {
		t.Errorf("open SECONDLY err = %v", err)
	}
}

// TestSplitEveryInstance splits each master at every instance and RDATE and
// checks that head and tail together are the master.
func TestSplitEveryInstance(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	syd := zone(t, "Australia/Sydney")
	wk := func(e ical.Event, loc *time.Location) []string {
		occ, err := ical.Expand(e, nil, utc(2025, 1, 1, 0, 0), utc(2027, 1, 1, 0, 0), loc)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(occ))
		for i, o := range occ {
			out[i] = ical.RecurrenceKey(o.Start) + "/" + ical.RecurrenceKey(o.End)
		}
		slices.Sort(out)
		return out
	}
	masters := map[string]struct {
		ev  ical.Event
		loc *time.Location
	}{
		"ny gap COUNT":    {ical.Event{Start: at(ny, 2026, 3, 1, 2, 30), End: at(ny, 2026, 3, 1, 3, 0), RRule: "FREQ=WEEKLY;COUNT=6"}, ny},
		"ny gap last":     {ical.Event{Start: at(ny, 2026, 3, 5, 2, 30), RRule: "FREQ=DAILY;COUNT=4"}, ny},
		"ny gap UNTIL":    {ical.Event{Start: at(ny, 2026, 3, 1, 2, 30), RRule: "FREQ=WEEKLY;UNTIL=20260315T120000Z"}, ny},
		"ny gap open":     {ical.Event{Start: at(ny, 2026, 3, 1, 2, 30), RRule: "FREQ=WEEKLY;COUNT=20"}, ny},
		"ny gap exdate":   {ical.Event{Start: at(ny, 2026, 3, 1, 2, 30), RRule: "FREQ=WEEKLY;COUNT=5", ExDates: []ical.EventTime{at(ny, 2026, 3, 15, 2, 30)}}, ny},
		"sydney fall":     {ical.Event{Start: at(syd, 2026, 9, 28, 2, 30), RRule: "FREQ=DAILY;COUNT=10"}, syd},
		"rdate mid":       {ical.Event{Start: ical.NewInstant(utc(2026, 1, 5, 9, 0)), RRule: "FREQ=WEEKLY;BYDAY=MO;COUNT=4", RDates: []ical.EventTime{ical.NewInstant(utc(2026, 1, 14, 9, 0))}}, time.UTC},
		"rdate after":     {ical.Event{Start: at(ny, 2026, 1, 5, 9, 0), RRule: "FREQ=WEEKLY;COUNT=2", RDates: []ical.EventTime{at(ny, 2026, 1, 20, 9, 0), at(ny, 2026, 1, 25, 9, 0)}}, ny},
		"rdate after UNT": {ical.Event{Start: at(ny, 2026, 1, 5, 9, 0), RRule: "FREQ=WEEKLY;UNTIL=20260113T000000Z", RDates: []ical.EventTime{at(ny, 2026, 1, 20, 9, 0)}}, ny},
		"rdate+exdate":    {ical.Event{Start: at(ny, 2026, 1, 5, 9, 0), RRule: "FREQ=WEEKLY;COUNT=5", RDates: []ical.EventTime{at(ny, 2026, 1, 14, 9, 0)}, ExDates: []ical.EventTime{at(ny, 2026, 1, 19, 9, 0)}}, ny},
		"rdate in gap":    {ical.Event{Start: at(ny, 2026, 3, 1, 9, 0), RRule: "FREQ=WEEKLY;COUNT=4", RDates: []ical.EventTime{ical.NewInstant(utc(2026, 3, 8, 7, 30))}}, ny},
		"monthly 31":      {ical.Event{Start: at(ny, 2026, 1, 31, 9, 0), RRule: "FREQ=MONTHLY;BYMONTHDAY=31;COUNT=6"}, ny},
		"hourly spring":   {ical.Event{Start: at(ny, 2026, 3, 8, 0, 0), RRule: "FREQ=HOURLY;COUNT=8"}, ny},
		"hourly fall":     {ical.Event{Start: at(ny, 2026, 11, 1, 0, 0), RRule: "FREQ=HOURLY;COUNT=8"}, ny},
		"all-day COUNT":   {ical.Event{Start: ical.NewDate(2026, 3, 1), RRule: "FREQ=DAILY;COUNT=5", RDates: []ical.EventTime{ical.NewDate(2026, 3, 10)}, ExDates: []ical.EventTime{ical.NewDate(2026, 3, 3)}}, time.UTC},
		"all-day UNTIL":   {ical.Event{Start: ical.NewDate(2026, 3, 1), End: ical.NewDate(2026, 3, 3), RRule: "FREQ=WEEKLY;UNTIL=20260322"}, time.UTC},
		"floating gap":    {ical.Event{Start: ical.NewFloating(2026, 3, 1, 2, 30, 0), RRule: "FREQ=WEEKLY;COUNT=4"}, ny},
		"open":            {ical.Event{Start: at(ny, 2026, 3, 1, 2, 30), End: at(ny, 2026, 3, 1, 3, 30), RRule: "FREQ=WEEKLY"}, ny},
	}
	for name, m := range masters {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			occ, err := ical.Expand(m.ev, nil, utc(2025, 1, 1, 0, 0), utc(2027, 1, 1, 0, 0), m.loc)
			if err != nil {
				t.Fatal(err)
			}
			want := wk(m.ev, m.loc)
			splits := 0
			for i, o := range occ {
				if i == 0 {
					continue
				}
				if m.ev.RRule == "FREQ=WEEKLY" && i > 12 {
					break
				}
				head, tail, err := ical.SplitRecurrence(m.ev, o.RecurrenceID, m.loc)
				if err != nil {
					t.Errorf("split at %s: %v", ical.RecurrenceKey(o.RecurrenceID), err)
					continue
				}
				splits++
				if got := slices.Concat(wk(head, m.loc), wk(tail, m.loc)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
					t.Errorf("split at %s: head+tail = %v, want %v (head %q tail %q)", ical.RecurrenceKey(o.RecurrenceID), got, want, head.RRule, tail.RRule)
				}
			}
			if splits == 0 {
				t.Error("no split point")
			}
		})
	}
}

func TestExpandNeverMatchingSubDailyRuleFailsFast(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{
		"FREQ=MINUTELY;BYSETPOS=2",
		"FREQ=SECONDLY;BYSETPOS=2",
		"FREQ=SECONDLY;BYHOUR=3;BYMINUTE=0;BYSECOND=0;BYSETPOS=2",
		"FREQ=HOURLY;INTERVAL=24;BYHOUR=3",
		"FREQ=MINUTELY;INTERVAL=1440;BYHOUR=3",
		"FREQ=SECONDLY;INTERVAL=3600;BYMINUTE=1",
	} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			master := ical.Event{Start: ical.NewInstant(utc(2026, 1, 1, 0, 0)), RRule: rule}
			done := make(chan error, 1)
			go func() {
				_, err := ical.Expand(master, nil, utc(2026, 1, 1, 0, 0), utc(2026, 1, 2, 0, 0), time.UTC)
				done <- err
			}()
			select {
			case err := <-done:
				// Rejected up front, as an invalid rule. The limits on the work
				// done return ErrTooManyInstances alone.
				if !errors.Is(err, ical.ErrTooManyInstances) || !errors.Is(err, ical.ErrInvalidRule) {
					t.Errorf("err = %v, want ErrInvalidRule and ErrTooManyInstances", err)
				}
			case <-time.After(time.Minute): // only guards against a hang
				t.Fatal("Expand did not return")
			}
		})
	}
}

func TestSplitRecurrenceBeforeStart(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2026, 1, 5, 9, 0), RRule: "FREQ=WEEKLY;COUNT=3", RDates: []ical.EventTime{at(ny, 2026, 1, 1, 9, 0)}}
	if _, _, err := ical.SplitRecurrence(master, at(ny, 2026, 1, 1, 9, 0), ny); !errors.Is(err, ical.ErrSplitAtStart) {
		t.Errorf("err = %v, want ErrSplitAtStart", err)
	}
}

func TestExpandSubDailyTimeOfDayFilters(t *testing.T) {
	t.Parallel()
	// Every 15 minutes between 09:00 and 10:59 is a legitimate rule.
	master := ical.Event{Start: ical.NewInstant(utc(2026, 1, 1, 9, 0)), RRule: "FREQ=MINUTELY;INTERVAL=15;BYHOUR=9,10"}
	occ, err := ical.Expand(master, nil, utc(2026, 1, 5, 0, 0), utc(2026, 1, 6, 0, 0), time.UTC)
	if err != nil || len(occ) != 8 {
		t.Errorf("occ = %d, err = %v", len(occ), err)
	}
}
