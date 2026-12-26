package ical_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ical"
)

func TestExpandWallClockAcrossDST(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	berlin := zone(t, "Europe/Berlin")
	sydney := zone(t, "Australia/Sydney")
	tests := []struct {
		name     string
		loc      *time.Location
		master   ical.Event
		from, to time.Time
		want     []string
	}{
		{
			name:   "spring forward keeps 09:30",
			loc:    ny,
			master: ical.Event{Start: at(ny, 2024, 3, 8, 9, 30), RRule: "FREQ=DAILY;COUNT=4"},
			from:   utc(2024, 3, 1, 0, 0), to: utc(2024, 4, 1, 0, 0),
			want: []string{"2024-03-08 09:30 -0500", "2024-03-09 09:30 -0500", "2024-03-10 09:30 -0400", "2024-03-11 09:30 -0400"},
		},
		{
			name:   "fall back keeps 09:30",
			loc:    ny,
			master: ical.Event{Start: at(ny, 2024, 11, 1, 9, 30), RRule: "FREQ=DAILY;COUNT=4"},
			from:   utc(2024, 10, 1, 0, 0), to: utc(2024, 12, 1, 0, 0),
			want: []string{"2024-11-01 09:30 -0400", "2024-11-02 09:30 -0400", "2024-11-03 09:30 -0500", "2024-11-04 09:30 -0500"},
		},
		{
			name:   "nonexistent local time uses the offset before the gap",
			loc:    ny,
			master: ical.Event{Start: at(ny, 2024, 3, 9, 2, 30), RRule: "FREQ=DAILY;COUNT=3"},
			from:   utc(2024, 3, 1, 0, 0), to: utc(2024, 4, 1, 0, 0),
			want: []string{"2024-03-09 02:30 -0500", "2024-03-10 03:30 -0400", "2024-03-11 02:30 -0400"},
		},
		{
			name:   "ambiguous local time is the first occurrence",
			loc:    ny,
			master: ical.Event{Start: at(ny, 2024, 11, 2, 1, 30), RRule: "FREQ=DAILY;COUNT=3"},
			from:   utc(2024, 11, 1, 0, 0), to: utc(2024, 12, 1, 0, 0),
			want: []string{"2024-11-02 01:30 -0400", "2024-11-03 01:30 -0400", "2024-11-04 01:30 -0500"},
		},
		{
			name:   "weekly in Berlin across the last Sunday of March",
			loc:    berlin,
			master: ical.Event{Start: at(berlin, 2024, 3, 24, 18, 0), RRule: "FREQ=WEEKLY;COUNT=3"},
			from:   utc(2024, 3, 1, 0, 0), to: utc(2024, 5, 1, 0, 0),
			want: []string{"2024-03-24 18:00 +0100", "2024-03-31 18:00 +0200", "2024-04-07 18:00 +0200"},
		},
		{
			name:   "southern hemisphere",
			loc:    sydney,
			master: ical.Event{Start: at(sydney, 2024, 4, 5, 10, 0), RRule: "FREQ=DAILY;COUNT=3"},
			from:   utc(2024, 3, 1, 0, 0), to: utc(2024, 5, 1, 0, 0),
			want: []string{"2024-04-05 10:00 +1100", "2024-04-06 10:00 +1100", "2024-04-07 10:00 +1000"},
		},
		{
			name:   "monthly BYSETPOS last weekday",
			loc:    ny,
			master: ical.Event{Start: at(ny, 2024, 2, 29, 9, 0), RRule: "FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1;COUNT=3"},
			from:   utc(2024, 1, 1, 0, 0), to: utc(2024, 12, 1, 0, 0),
			want: []string{"2024-02-29 09:00 -0500", "2024-03-29 09:00 -0400", "2024-04-30 09:00 -0400"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			occ, err := ical.Expand(tt.master, nil, tt.from, tt.to, tt.loc)
			if err != nil {
				t.Fatal(err)
			}
			if got := starts(t, occ, tt.loc); !slices.Equal(got, tt.want) {
				t.Errorf("starts = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExpandUTCShiftsWithDST(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 9, 9, 30), RRule: "FREQ=DAILY;COUNT=2"}
	occ, err := ical.Expand(master, nil, utc(2024, 3, 1, 0, 0), utc(2024, 4, 1, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{occ[0].Start.Instant(nil).UTC().Format(time.RFC3339), occ[1].Start.Instant(nil).UTC().Format(time.RFC3339)}
	want := []string{"2024-03-09T14:30:00Z", "2024-03-10T13:30:00Z"}
	if !slices.Equal(got, want) {
		t.Errorf("UTC = %v, want %v", got, want)
	}
}

func TestExpandDurationAndEnd(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 9, 23, 0), End: at(ny, 2024, 3, 10, 1, 0), RRule: "FREQ=DAILY;COUNT=2"}
	occ, err := ical.Expand(master, nil, utc(2024, 3, 1, 0, 0), utc(2024, 4, 1, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	if len(occ) != 2 {
		t.Fatalf("got %d occurrences", len(occ))
	}
	for i, o := range occ {
		if d := o.End.Instant(ny).Sub(o.Start.Instant(ny)); d != 2*time.Hour {
			t.Errorf("occurrence %d lasts %v, want 2h", i, d)
		}
	}
}

func TestExpandAllDay(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	tests := []struct {
		name   string
		master ical.Event
		want   []string
		ends   []string
	}{
		{
			name:   "daily across DST stays on dates",
			master: ical.Event{Start: ical.NewDate(2024, 3, 9), RRule: "FREQ=DAILY;COUNT=3"},
			want:   []string{"20240309", "20240310", "20240311"},
			ends:   []string{"20240310", "20240311", "20240312"},
		},
		{
			name:   "multi-day event",
			master: ical.Event{Start: ical.NewDate(2024, 12, 30), End: ical.NewDate(2025, 1, 2), RRule: "FREQ=YEARLY;COUNT=2"},
			want:   []string{"20241230", "20251230"},
			ends:   []string{"20250102", "20260102"},
		},
		{
			name:   "UNTIL date is inclusive",
			master: ical.Event{Start: ical.NewDate(2024, 1, 1), RRule: "FREQ=DAILY;UNTIL=20240103"},
			want:   []string{"20240101", "20240102", "20240103"},
			ends:   []string{"20240102", "20240103", "20240104"},
		},
		{
			name:   "EXDATE and RDATE",
			master: ical.Event{Start: ical.NewDate(2024, 1, 1), RRule: "FREQ=DAILY;COUNT=4", ExDates: []ical.EventTime{ical.NewDate(2024, 1, 2)}, RDates: []ical.EventTime{ical.NewDate(2024, 1, 10)}},
			want:   []string{"20240101", "20240103", "20240104", "20240110"},
			ends:   []string{"20240102", "20240104", "20240105", "20240111"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			occ, err := ical.Expand(tt.master, nil, utc(2023, 1, 1, 0, 0), utc(2030, 1, 1, 0, 0), ny)
			if err != nil {
				t.Fatal(err)
			}
			var got, ends []string
			for _, o := range occ {
				got = append(got, ical.RecurrenceKey(o.Start))
				ends = append(ends, ical.RecurrenceKey(o.End))
			}
			if !slices.Equal(got, tt.want) || !slices.Equal(ends, tt.ends) {
				t.Errorf("starts = %v ends = %v, want %v %v", got, ends, tt.want, tt.ends)
			}
		})
	}
}

func TestExpandCountUntilEdges(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	start := at(ny, 2024, 1, 1, 9, 0)
	tests := []struct {
		name  string
		rrule string
		start ical.EventTime
		n     int
	}{
		{"COUNT=1 is only DTSTART", "FREQ=DAILY;COUNT=1", start, 1},
		{"UNTIL equal to an instance is inclusive", "FREQ=DAILY;UNTIL=20240103T140000Z", start, 3},
		{"UNTIL one second before an instance excludes it", "FREQ=DAILY;UNTIL=20240103T135959Z", start, 2},
		{"UNTIL before DTSTART keeps DTSTART", "FREQ=DAILY;UNTIL=20231201T000000Z", start, 1},
		{"UNTIL date on a timed series covers the whole day", "FREQ=DAILY;UNTIL=20240103", start, 3},
		{"DTSTART not matching the rule counts as the first instance", "FREQ=WEEKLY;BYDAY=WE;COUNT=3", start, 3}, // Monday + 2 Wednesdays
		{"floating UNTIL", "FREQ=DAILY;UNTIL=20240102T090000", start, 2},
		{"RRULE prefix", "RRULE:FREQ=DAILY;COUNT=2", start, 2},
		{"floating event", "FREQ=DAILY;COUNT=5", ical.NewFloating(2024, 1, 1, 9, 0, 0), 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			occ, err := ical.Expand(ical.Event{Start: tt.start, RRule: tt.rrule}, nil, utc(2023, 1, 1, 0, 0), utc(2025, 1, 1, 0, 0), ny)
			if err != nil {
				t.Fatal(err)
			}
			if len(occ) != tt.n {
				t.Errorf("got %d occurrences %v, want %d", len(occ), starts(t, occ, ny), tt.n)
			}
		})
	}
}

func TestExpandWindow(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 1, 1, 9, 0), End: at(ny, 2024, 1, 1, 10, 0), RRule: "FREQ=DAILY"}
	tests := []struct {
		name     string
		from, to time.Time
		want     []string
	}{
		{"start inside", utc(2024, 1, 3, 0, 0), utc(2024, 1, 5, 0, 0), []string{"2024-01-03 09:00 -0500", "2024-01-04 09:00 -0500"}},
		{"to is exclusive", utc(2024, 1, 3, 14, 0), utc(2024, 1, 4, 14, 0), []string{"2024-01-03 09:00 -0500"}},
		{"running event overlaps from", utc(2024, 1, 3, 14, 30), utc(2024, 1, 3, 20, 0), []string{"2024-01-03 09:00 -0500"}},
		{"end is exclusive", utc(2024, 1, 3, 15, 0), utc(2024, 1, 3, 20, 0), nil},
		{"empty window", utc(2024, 1, 3, 0, 0), utc(2024, 1, 3, 0, 0), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			occ, err := ical.Expand(master, nil, tt.from, tt.to, ny)
			if err != nil {
				t.Fatal(err)
			}
			if got := starts(t, occ, ny); !slices.Equal(got, tt.want) && (len(got) != 0 || len(tt.want) != 0) {
				t.Errorf("starts = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExpandOverridesAndExDates(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{
		Start:   at(ny, 2024, 3, 4, 9, 0),
		End:     at(ny, 2024, 3, 4, 10, 0),
		RRule:   "FREQ=DAILY;COUNT=6",
		ExDates: []ical.EventTime{at(ny, 2024, 3, 5, 9, 0)},
	}
	overrides := []ical.Override{
		// Moved later the same day; recurrence ID written in UTC.
		{RecurrenceID: ical.NewInstant(utc(2024, 3, 6, 14, 0)), Start: at(ny, 2024, 3, 6, 15, 0), End: at(ny, 2024, 3, 6, 16, 30)},
		{RecurrenceID: at(ny, 2024, 3, 7, 9, 0), Canceled: true},
		// Moved into the window from outside it.
		{RecurrenceID: at(ny, 2024, 3, 9, 9, 0), Start: at(ny, 2024, 3, 8, 12, 0)},
		// Excluded start: override ignored.
		{RecurrenceID: at(ny, 2024, 3, 5, 9, 0), Start: at(ny, 2024, 3, 5, 20, 0)},
	}
	occ, err := ical.Expand(master, overrides, utc(2024, 3, 1, 0, 0), utc(2024, 3, 9, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2024-03-04 09:00 -0500", "2024-03-06 15:00 -0500", "2024-03-08 09:00 -0500", "2024-03-08 12:00 -0500"}
	if got := starts(t, occ, ny); !slices.Equal(got, want) {
		t.Fatalf("starts = %v, want %v", got, want)
	}
	if occ[0].Override != nil || occ[1].Override != &overrides[0] || occ[3].Override != &overrides[2] {
		t.Errorf("unexpected Override pointers: %v", occ)
	}
	if got := ical.RecurrenceKey(occ[1].RecurrenceID); got != "20240306T140000Z" {
		t.Errorf("RecurrenceID = %q", got)
	}
	if d := occ[1].End.Instant(ny).Sub(occ[1].Start.Instant(ny)); d != 90*time.Minute {
		t.Errorf("override length = %v", d)
	}
	if d := occ[3].End.Instant(ny).Sub(occ[3].Start.Instant(ny)); d != time.Hour {
		t.Errorf("override without End keeps the length, got %v", d)
	}
}

func TestExpandAllDayExDateOnTimedSeries(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=DAILY;COUNT=3", ExDates: []ical.EventTime{ical.NewDate(2024, 3, 5)}}
	occ, err := ical.Expand(master, nil, utc(2024, 3, 1, 0, 0), utc(2024, 4, 1, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := starts(t, occ, ny), []string{"2024-03-04 09:00 -0500", "2024-03-06 09:00 -0500"}; !slices.Equal(got, want) {
		t.Errorf("starts = %v, want %v", got, want)
	}
}

func TestExpandSingleEventAndRDates(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RDates: []ical.EventTime{at(ny, 2024, 3, 4, 9, 0), at(ny, 2024, 3, 20, 9, 0)}}
	occ, err := ical.Expand(master, nil, utc(2024, 3, 1, 0, 0), utc(2024, 4, 1, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := starts(t, occ, ny), []string{"2024-03-04 09:00 -0500", "2024-03-20 09:00 -0400"}; !slices.Equal(got, want) {
		t.Errorf("starts = %v, want %v", got, want)
	}
}

func TestExpandFloatingUsesLoc(t *testing.T) {
	t.Parallel()
	tokyo := zone(t, "Asia/Tokyo")
	master := ical.Event{Start: ical.NewFloating(2024, 1, 1, 9, 0, 0), RRule: "FREQ=DAILY;COUNT=2"}
	occ, err := ical.Expand(master, nil, utc(2023, 12, 31, 0, 0), utc(2024, 1, 5, 0, 0), tokyo)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := starts(t, occ, tokyo), []string{"2024-01-01 09:00 +0900", "2024-01-02 09:00 +0900"}; !slices.Equal(got, want) {
		t.Errorf("starts = %v, want %v", got, want)
	}
}

func TestExpandErrors(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	start := at(ny, 2024, 1, 1, 9, 0)
	tests := []struct {
		name   string
		master ical.Event
		want   error
	}{
		{"no start", ical.Event{RRule: "FREQ=DAILY"}, ical.ErrInvalidEventTime},
		{"no FREQ", ical.Event{Start: start, RRule: "COUNT=3"}, ical.ErrInvalidRule},
		{"COUNT and UNTIL", ical.Event{Start: start, RRule: "FREQ=DAILY;COUNT=3;UNTIL=20240201"}, ical.ErrInvalidRule},
		{"bad UNTIL", ical.Event{Start: start, RRule: "FREQ=DAILY;UNTIL=soon"}, ical.ErrInvalidRule},
		{"bad COUNT", ical.Event{Start: start, RRule: "FREQ=DAILY;COUNT=0"}, ical.ErrInvalidRule},
		{"bad FREQ", ical.Event{Start: start, RRule: "FREQ=SOMETIMES"}, ical.ErrInvalidRule},
		{"malformed part", ical.Event{Start: start, RRule: "FREQ=DAILY;;X"}, ical.ErrInvalidRule},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ical.Expand(tt.master, nil, utc(2024, 1, 1, 0, 0), utc(2024, 2, 1, 0, 0), ny)
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func FuzzExpand(f *testing.F) {
	f.Add("FREQ=DAILY;COUNT=3")
	f.Add("FREQ=WEEKLY;BYDAY=MO,-1FR;UNTIL=20250101T000000Z")
	f.Add("FREQ=MONTHLY;BYMONTHDAY=-1;INTERVAL=2")
	f.Add("FREQ=YEARLY;BYWEEKNO=20;BYDAY=MO")
	loc := time.FixedZone("X", 3600)
	f.Fuzz(func(t *testing.T, rule string) {
		if len(rule) > 200 {
			return
		}
		ev := ical.Event{Start: ical.NewInstant(time.Date(2024, 1, 1, 9, 0, 0, 0, loc)), RRule: rule}
		// Only the absence of panics and hangs is checked: bound the work.
		if _, err := ical.Expand(ev, nil, utc(2024, 1, 1, 0, 0), utc(2024, 1, 3, 0, 0), loc); err != nil {
			return
		}
	})
}

func TestExpandIsBounded(t *testing.T) {
	t.Parallel()
	// Reaching the limit means generating MaxIterations instances, which is
	// slow under the race detector. The limit does not depend on the frequency
	// or the caller, so each caller runs it once, with one of the two.
	//
	// The message is checked as well as the sentinel: without the instance
	// limit, the cap on periods returns the same sentinel, four times later.
	instanceLimit := fmt.Sprintf("more than %d instances", ical.MaxIterations)
	check := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, ical.ErrTooManyInstances) || !strings.Contains(err.Error(), instanceLimit) {
			t.Errorf("err = %v, want ErrTooManyInstances: %s", err, instanceLimit)
		}
	}
	start := ical.NewInstant(utc(2000, 1, 1, 0, 0))
	t.Run("Expand", func(t *testing.T) {
		t.Parallel()
		master := ical.Event{Start: start, RRule: "FREQ=MINUTELY"}
		_, err := ical.Expand(master, nil, utc(2026, 1, 1, 0, 0), utc(2026, 1, 1, 0, 5), time.UTC)
		check(t, err)
	})
	t.Run("SplitRecurrence", func(t *testing.T) {
		t.Parallel()
		master := ical.Event{Start: start, RRule: "FREQ=SECONDLY"}
		_, _, err := ical.SplitRecurrence(master, ical.NewInstant(utc(2026, 1, 1, 0, 0)), time.UTC)
		check(t, err)
	})
	t.Run("reasonable rules are fine", func(t *testing.T) {
		t.Parallel()
		master := ical.Event{Start: ical.NewInstant(utc(2000, 1, 1, 0, 0)), RRule: "FREQ=HOURLY"}
		occ, err := ical.Expand(master, nil, utc(2026, 1, 1, 0, 0), utc(2026, 1, 1, 3, 0), time.UTC)
		if err != nil || len(occ) != 3 {
			t.Errorf("occ = %d, err = %v", len(occ), err)
		}
	})
}

func TestExpandHourlyAcrossSpringForward(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2026, 3, 8, 0, 0), RRule: "FREQ=HOURLY;COUNT=5"}
	occ, err := ical.Expand(master, nil, utc(2026, 3, 8, 0, 0), utc(2026, 3, 9, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	// The 02:00 instance is shifted to 03:00, duplicates the next one and
	// still counts towards COUNT.
	want := []string{"2026-03-08 00:00 -0500", "2026-03-08 01:00 -0500", "2026-03-08 03:00 -0400", "2026-03-08 04:00 -0400"}
	if got := starts(t, occ, ny); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestExpandSparseSubDailyRuleIsBounded(t *testing.T) {
	t.Parallel()
	master := ical.Event{Start: ical.NewInstant(utc(1800, 1, 1, 0, 0)), RRule: "FREQ=SECONDLY;BYHOUR=3;BYMINUTE=0;BYSECOND=0"}
	_, err := ical.Expand(master, nil, utc(2026, 1, 1, 0, 0), utc(2026, 1, 2, 0, 0), time.UTC)
	if !errors.Is(err, ical.ErrTooManyInstances) {
		t.Errorf("err = %v, want ErrTooManyInstances", err)
	}
	// The rule matches once a day, far too rarely to reach the instance
	// limit before the window: the work is bounded by the periods stepped
	// through, at most 4*MaxIterations seconds from DTSTART.
	end := utc(1800, 1, 1, 0, 0).Add(4 * ical.MaxIterations * time.Second)
	days := int(end.Sub(utc(1800, 1, 1, 3, 0)) / (24 * time.Hour))
	n, last, err := ical.CountInstances(master)
	if !errors.Is(err, ical.ErrTooManyInstances) {
		t.Errorf("count err = %v, want ErrTooManyInstances", err)
	}
	// DTSTART, then 03:00 of its day and of each of the following days.
	if want := days + 2; n != want || last.After(end) {
		t.Errorf("instances = %d up to %v, want %d up to %v", n, last, want, end)
	}
	if _, _, err := ical.SplitRecurrence(master, ical.NewInstant(utc(2026, 1, 1, 3, 0)), time.UTC); !errors.Is(err, ical.ErrTooManyInstances) {
		t.Errorf("split err = %v, want ErrTooManyInstances", err)
	}
}
