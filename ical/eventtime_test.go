package ical_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ical"
)

func TestParseEventTime(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, value, tzid string
		kind              ical.Kind
		key, str, tzidOut string
		err               bool
	}{
		{name: "date", value: "20240310", kind: ical.KindDate, key: "20240310", str: "20240310"},
		{name: "date ignores TZID", value: "20240310", tzid: "Europe/Berlin", kind: ical.KindDate, key: "20240310", str: "20240310"},
		{name: "utc", value: "20240310T143000Z", kind: ical.KindInstant, key: "20240310T143000Z", str: "20240310T143000Z"},
		{name: "utc ignores TZID", value: "20240310T143000Z", tzid: "Europe/Berlin", kind: ical.KindInstant, key: "20240310T143000Z", str: "20240310T143000Z"},
		{name: "floating", value: "20240310T093000", kind: ical.KindFloating, key: "20240310T093000", str: "20240310T093000"},
		{name: "zoned", value: "20240310T093000", tzid: "America/New_York", kind: ical.KindInstant, key: "20240310T133000Z", str: "TZID=America/New_York:20240310T093000", tzidOut: "America/New_York"},
		{name: "zoned in a gap", value: "20240310T023000", tzid: "America/New_York", kind: ical.KindInstant, key: "20240310T073000Z", str: "TZID=America/New_York:20240310T033000", tzidOut: "America/New_York"},
		{name: "unknown zone", value: "20240310T093000", tzid: "Mars/Olympus", err: true},
		{name: "garbage", value: "tomorrow", err: true},
		{name: "bad date", value: "20241310", err: true},
		{name: "bad utc", value: "20240310T253000Z", err: true},
		{name: "empty", value: "", err: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			et, err := ical.ParseEventTime(tt.value, tt.tzid)
			if tt.err {
				if !errors.Is(err, ical.ErrInvalidEventTime) {
					t.Fatalf("err = %v, want ErrInvalidEventTime", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if et.Kind() != tt.kind || ical.RecurrenceKey(et) != tt.key || et.String() != tt.str || et.TZID() != tt.tzidOut {
				t.Errorf("got kind=%v key=%q string=%q tzid=%q", et.Kind(), ical.RecurrenceKey(et), et.String(), et.TZID())
			}
		})
	}
}

func TestEventTimeInstant(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	tests := []struct {
		name string
		et   ical.EventTime
		def  *time.Location
		want string
	}{
		{"date at midnight in def", ical.NewDate(2024, 3, 10), ny, "2024-03-10T05:00:00Z"},
		{"date with nil def is UTC", ical.NewDate(2024, 3, 10), nil, "2024-03-10T00:00:00Z"},
		{"floating in def", ical.NewFloating(2024, 7, 1, 9, 0, 0), ny, "2024-07-01T13:00:00Z"},
		{"floating gap uses offset before", ical.NewFloating(2024, 3, 10, 2, 30, 0), ny, "2024-03-10T07:30:00Z"},
		{"floating overlap is the first", ical.NewFloating(2024, 11, 3, 1, 30, 0), ny, "2024-11-03T05:30:00Z"},
		{"instant ignores def", at(ny, 2024, 1, 1, 12, 0), time.UTC, "2024-01-01T17:00:00Z"},
		{"zero", ical.EventTime{}, ny, "0001-01-01T00:00:00Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.et.Instant(tt.def).UTC().Format(time.RFC3339); got != tt.want {
				t.Errorf("Instant = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestEventTimeAccessors(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	i := at(ny, 2024, 3, 10, 9, 30)
	d := ical.NewDate(2024, 3, 10)
	f := ical.NewFloating(2024, 3, 10, 9, 30, 0)
	if !(ical.EventTime{}).IsZero() || i.IsZero() || !d.IsDate() || !f.IsFloating() || i.IsDate() || i.IsFloating() {
		t.Error("kind predicates")
	}
	if i.Location() != ny || d.Location() != nil || f.Location() != nil {
		t.Error("Location")
	}
	if got := i.Wall().Format("2006-01-02T15:04:05"); got != "2024-03-10T09:30:00" {
		t.Errorf("Wall = %s", got)
	}
	if !d.Wall().Equal(utc(2024, 3, 10, 0, 0)) || !(ical.EventTime{}).Wall().IsZero() {
		t.Error("Wall of date or zero")
	}
	if !i.Equal(ical.NewInstant(utc(2024, 3, 10, 13, 30)), nil) || i.Equal(d, ny) || !d.Equal(ical.NewDate(2024, 3, 10), ny) || !f.Equal(i, ny) {
		t.Error("Equal")
	}
	if (ical.EventTime{}).Equal(d, ny) || !(ical.EventTime{}).Equal(ical.EventTime{}, ny) {
		t.Error("Equal with zero")
	}
	if ical.NewInstant(time.Time{}).Kind() != ical.KindInvalid {
		t.Error("zero time makes the zero EventTime")
	}
	for k, want := range map[ical.Kind]string{ical.KindDate: "date", ical.KindFloating: "floating", ical.KindInstant: "instant", ical.KindInvalid: "invalid"} {
		if k.String() != want {
			t.Errorf("Kind(%d).String() = %q", k, k.String())
		}
	}
	if ical.NewInstant(utc(2024, 3, 10, 13, 30)).TZID() != "" || (ical.EventTime{}).Value() != "" || ical.RecurrenceKey(ical.EventTime{}) != "" {
		t.Error("UTC and zero values")
	}
}

func TestRecurrenceKeyRoundTrip(t *testing.T) {
	t.Parallel()
	ny := zone(t, "America/New_York")
	tests := []struct {
		name string
		et   ical.EventTime
		key  string
	}{
		{"date", ical.NewDate(2024, 12, 31), "20241231"},
		{"instant is written in UTC", at(ny, 2024, 7, 4, 20, 0), "20240705T000000Z"},
		{"floating", ical.NewFloating(2024, 7, 4, 20, 0, 0), "20240704T200000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ical.RecurrenceKey(tt.et); got != tt.key {
				t.Fatalf("key = %q, want %q", got, tt.key)
			}
			back, err := ical.ParseRecurrenceKey(tt.key)
			if err != nil {
				t.Fatal(err)
			}
			if back.Kind() != tt.et.Kind() || !back.Equal(tt.et, time.UTC) || ical.RecurrenceKey(back) != tt.key {
				t.Errorf("round trip = %v", back)
			}
		})
	}
	if _, err := ical.ParseRecurrenceKey(""); !errors.Is(err, ical.ErrInvalidEventTime) {
		t.Errorf("empty key: %v", err)
	}
}

func FuzzParseRecurrenceKey(f *testing.F) {
	for _, s := range []string{"20240310", "20240310T143000Z", "20240310T143000", "", "2024", "x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		et, err := ical.ParseRecurrenceKey(s)
		if err != nil {
			return
		}
		if got := ical.RecurrenceKey(et); got != s {
			t.Errorf("ParseRecurrenceKey(%q) round-trips to %q", s, got)
		}
	})
}

func TestParseEventTimeLowercaseZ(t *testing.T) {
	t.Parallel()
	// A lowercase z is not a valid UTC designator: the value is rejected
	// consistently instead of being half-accepted.
	if _, err := ical.ParseEventTime("20240308T143000z", "America/New_York"); err == nil {
		t.Error("lowercase z was accepted")
	}
}
