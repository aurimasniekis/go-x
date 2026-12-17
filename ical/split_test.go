package ical_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ical"
)

func keys(ts []ical.EventTime) []string {
	var out []string
	for _, t := range ts {
		out = append(out, ical.RecurrenceKey(t))
	}
	return out
}

func TestSplitRecurrenceCount(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), End: at(ny, 2024, 3, 4, 10, 0), RRule: "FREQ=DAILY;COUNT=10"}
	head, tail, err := ical.SplitRecurrence(master, at(ny, 2024, 3, 8, 9, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	if head.RRule != "FREQ=DAILY;UNTIL=20240308T135959Z" {
		t.Errorf("head rule = %q", head.RRule)
	}
	if tail.RRule != "FREQ=DAILY;COUNT=6" {
		t.Errorf("tail rule = %q (4 instances are before the split)", tail.RRule)
	}
	if got := ical.RecurrenceKey(tail.Start); got != "20240308T140000Z" {
		t.Errorf("tail start = %q", got)
	}
	if d := tail.End.Instant(ny).Sub(tail.Start.Instant(ny)); d != time.Hour {
		t.Errorf("tail length = %v", d)
	}
	// Together the two series are the original one.
	all := func(e ical.Event) []string {
		occ, err := ical.Expand(e, nil, utc(2024, 1, 1, 0, 0), utc(2025, 1, 1, 0, 0), ny)
		if err != nil {
			t.Fatal(err)
		}
		return starts(t, occ, ny)
	}
	if got, want := slices.Concat(all(head), all(tail)), all(master); !slices.Equal(got, want) {
		t.Errorf("head+tail = %v, want %v", got, want)
	}
	if n := len(all(head)); n != 4 {
		t.Errorf("head has %d instances, want 4", n)
	}
}

func TestSplitRecurrence(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	tests := []struct {
		name               string
		master             ical.Event
		at                 ical.EventTime
		headRule, tailRule string
		headEx, tailEx     []string
		tailRDates         []string
		tailStart          string
	}{
		{
			name:     "no COUNT keeps no COUNT",
			master:   ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=WEEKLY;BYDAY=MO"},
			at:       at(ny, 2024, 3, 18, 9, 0),
			headRule: "FREQ=WEEKLY;BYDAY=MO;UNTIL=20240318T125959Z", tailRule: "FREQ=WEEKLY;BYDAY=MO",
			tailStart: "20240318T130000Z",
		},
		{
			name:     "UNTIL stays on the tail",
			master:   ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=DAILY;UNTIL=20240331T000000Z"},
			at:       at(ny, 2024, 3, 10, 9, 0),
			headRule: "FREQ=DAILY;UNTIL=20240310T125959Z", tailRule: "FREQ=DAILY;UNTIL=20240331T000000Z",
			tailStart: "20240310T130000Z",
		},
		{
			name:     "all-day uses the previous date",
			master:   ical.Event{Start: ical.NewDate(2024, 3, 1), RRule: "FREQ=DAILY;COUNT=5"},
			at:       ical.NewDate(2024, 3, 3),
			headRule: "FREQ=DAILY;UNTIL=20240302", tailRule: "FREQ=DAILY;COUNT=3",
			tailStart: "20240303",
		},
		{
			name:     "floating",
			master:   ical.Event{Start: ical.NewFloating(2024, 3, 1, 9, 0, 0), RRule: "FREQ=DAILY;COUNT=5"},
			at:       ical.NewFloating(2024, 3, 2, 9, 0, 0),
			headRule: "FREQ=DAILY;UNTIL=20240302T085959", tailRule: "FREQ=DAILY;COUNT=4",
			tailStart: "20240302T090000",
		},
		{
			name:     "split point in another zone",
			master:   ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=DAILY;COUNT=5"},
			at:       ical.NewInstant(utc(2024, 3, 6, 14, 0)),
			headRule: "FREQ=DAILY;UNTIL=20240306T135959Z", tailRule: "FREQ=DAILY;COUNT=3",
			tailStart: "20240306T140000Z",
		},
		{
			name: "EXDATEs and RDATEs are divided",
			master: ical.Event{
				Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=DAILY;COUNT=10",
				ExDates: []ical.EventTime{at(ny, 2024, 3, 5, 9, 0), at(ny, 2024, 3, 9, 9, 0)},
				RDates:  []ical.EventTime{at(ny, 2024, 3, 20, 9, 0)},
			},
			at:       at(ny, 2024, 3, 8, 9, 0),
			headRule: "FREQ=DAILY;UNTIL=20240308T135959Z", tailRule: "FREQ=DAILY;COUNT=6",
			headEx: []string{"20240305T140000Z"}, tailEx: []string{"20240309T140000Z"},
			tailRDates: []string{"20240320T130000Z"},
			tailStart:  "20240308T140000Z",
		},
		{
			name:     "excluded instances still count",
			master:   ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=DAILY;COUNT=5", ExDates: []ical.EventTime{at(ny, 2024, 3, 5, 9, 0)}},
			at:       at(ny, 2024, 3, 6, 9, 0),
			headRule: "FREQ=DAILY;UNTIL=20240306T135959Z", tailRule: "FREQ=DAILY;COUNT=3",
			headEx: []string{"20240305T140000Z"}, tailStart: "20240306T140000Z",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			head, tail, err := ical.SplitRecurrence(tt.master, tt.at, ny)
			if err != nil {
				t.Fatal(err)
			}
			if head.RRule != tt.headRule || tail.RRule != tt.tailRule {
				t.Errorf("rules = %q / %q, want %q / %q", head.RRule, tail.RRule, tt.headRule, tt.tailRule)
			}
			if got := ical.RecurrenceKey(tail.Start); got != tt.tailStart {
				t.Errorf("tail start = %q, want %q", got, tt.tailStart)
			}
			if got := keys(head.ExDates); !slices.Equal(got, tt.headEx) {
				t.Errorf("head EXDATE = %v, want %v", got, tt.headEx)
			}
			if got := keys(tail.ExDates); !slices.Equal(got, tt.tailEx) {
				t.Errorf("tail EXDATE = %v, want %v", got, tt.tailEx)
			}
			if got := keys(tail.RDates); !slices.Equal(got, tt.tailRDates) {
				t.Errorf("tail RDATE = %v, want %v", got, tt.tailRDates)
			}
			if !head.Start.Equal(tt.master.Start, ny) {
				t.Errorf("head start changed to %v", head.Start)
			}
		})
	}
}

func TestSplitRecurrenceWallClockAcrossDST(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 8, 9, 30), RRule: "FREQ=DAILY;COUNT=5"}
	_, tail, err := ical.SplitRecurrence(master, at(ny, 2024, 3, 10, 9, 30), ny)
	if err != nil {
		t.Fatal(err)
	}
	occ, err := ical.Expand(tail, nil, utc(2024, 3, 1, 0, 0), utc(2024, 4, 1, 0, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2024-03-10 09:30 -0400", "2024-03-11 09:30 -0400", "2024-03-12 09:30 -0400"}
	if got := starts(t, occ, ny); !slices.Equal(got, want) {
		t.Errorf("tail starts = %v, want %v", got, want)
	}
}

func TestSplitRecurrenceErrors(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	rec := ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=DAILY;COUNT=3"}
	tests := []struct {
		name   string
		master ical.Event
		at     ical.EventTime
		want   error
	}{
		{"no rule", ical.Event{Start: rec.Start}, at(ny, 2024, 3, 5, 9, 0), ical.ErrNoRecurrence},
		{"first instance", rec, rec.Start, ical.ErrSplitAtStart},
		{"first instance in another zone", rec, ical.NewInstant(utc(2024, 3, 4, 14, 0)), ical.ErrSplitAtStart},
		{"not on the rule", rec, at(ny, 2024, 3, 5, 10, 0), ical.ErrNotInstance},
		{"after COUNT", rec, at(ny, 2024, 3, 7, 9, 0), ical.ErrNotInstance},
		{"zero split point", rec, ical.EventTime{}, ical.ErrInvalidEventTime},
		{"no start", ical.Event{RRule: "FREQ=DAILY"}, at(ny, 2024, 3, 5, 9, 0), ical.ErrInvalidEventTime},
		{"bad rule", ical.Event{Start: rec.Start, RRule: "FREQ=NEVER"}, at(ny, 2024, 3, 5, 9, 0), ical.ErrInvalidRule},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := ical.SplitRecurrence(tt.master, tt.at, ny); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestSplitRecurrenceRDate(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	master := ical.Event{Start: at(ny, 2024, 3, 4, 9, 0), RRule: "FREQ=WEEKLY;COUNT=2", RDates: []ical.EventTime{at(ny, 2024, 3, 6, 9, 0)}}
	head, tail, err := ical.SplitRecurrence(master, at(ny, 2024, 3, 6, 9, 0), ny)
	if err != nil {
		t.Fatal(err)
	}
	if head.RRule != "FREQ=WEEKLY;UNTIL=20240306T135959Z" || tail.RRule != "FREQ=WEEKLY;COUNT=1" || len(tail.RDates) != 1 {
		t.Errorf("head = %+v tail = %+v", head, tail)
	}
}
