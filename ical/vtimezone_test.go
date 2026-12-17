package ical_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	goical "github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"

	"github.com/aurimasniekis/go-x/ical"
)

func encode(tb testing.TB, c *goical.Component) string {
	tb.Helper()
	cal := goical.NewCalendar()
	cal.Props.SetText(goical.PropVersion, "2.0")
	cal.Props.SetText(goical.PropProductID, "-//go-x//ical test//EN")
	cal.Children = append(cal.Children, c)
	var b bytes.Buffer
	if err := goical.NewEncoder(&b).Encode(cal); err != nil {
		tb.Fatalf("encode: %v", err)
	}
	return strings.ReplaceAll(b.String(), "\r\n", "\n")
}

func TestVTimezoneGolden(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		zone     string
		from, to time.Time
		want     string
	}{
		{
			name: "America/New_York", zone: "America/New_York",
			from: utc(2024, 1, 1, 0, 0), to: utc(2026, 1, 1, 0, 0),
			want: `BEGIN:VTIMEZONE
TZID:America/New_York
BEGIN:STANDARD
DTSTART:20231231T190000
TZNAME:EST
TZOFFSETFROM:-0500
TZOFFSETTO:-0500
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:20240310T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=2SU;UNTIL=20250309T070000Z
TZNAME:EDT
TZOFFSETFROM:-0500
TZOFFSETTO:-0400
END:DAYLIGHT
BEGIN:STANDARD
DTSTART:20241103T020000
RRULE:FREQ=YEARLY;BYMONTH=11;BYDAY=1SU;UNTIL=20251102T060000Z
TZNAME:EST
TZOFFSETFROM:-0400
TZOFFSETTO:-0500
END:STANDARD
END:VTIMEZONE
`,
		},
		{
			name: "Europe/Berlin last Sunday", zone: "Europe/Berlin",
			from: utc(2024, 1, 1, 0, 0), to: utc(2025, 12, 1, 0, 0),
			want: `BEGIN:VTIMEZONE
TZID:Europe/Berlin
BEGIN:STANDARD
DTSTART:20240101T010000
TZNAME:CET
TZOFFSETFROM:+0100
TZOFFSETTO:+0100
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:20240331T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU;UNTIL=20250330T010000Z
TZNAME:CEST
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
END:DAYLIGHT
BEGIN:STANDARD
DTSTART:20241027T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU;UNTIL=20251026T010000Z
TZNAME:CET
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
END:STANDARD
END:VTIMEZONE
`,
		},
		{
			name: "single transition has no RRULE", zone: "Europe/Berlin",
			from: utc(2024, 1, 1, 0, 0), to: utc(2024, 6, 1, 0, 0),
			want: `BEGIN:VTIMEZONE
TZID:Europe/Berlin
BEGIN:STANDARD
DTSTART:20240101T010000
TZNAME:CET
TZOFFSETFROM:+0100
TZOFFSETTO:+0100
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:20240331T020000
TZNAME:CEST
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
END:DAYLIGHT
END:VTIMEZONE
`,
		},
		{
			name: "fixed offset zone", zone: "Asia/Kolkata",
			from: utc(2024, 1, 1, 0, 0), to: utc(2030, 1, 1, 0, 0),
			want: `BEGIN:VTIMEZONE
TZID:Asia/Kolkata
BEGIN:STANDARD
DTSTART:20240101T053000
TZNAME:IST
TZOFFSETFROM:+0530
TZOFFSETTO:+0530
END:STANDARD
END:VTIMEZONE
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := ical.VTimezone(zone(t, tt.zone), tt.from, tt.to)
			if err != nil {
				t.Fatal(err)
			}
			got := encode(t, c)
			got = strings.TrimSuffix(strings.TrimPrefix(got, "BEGIN:VCALENDAR\nPRODID:-//go-x//ical test//EN\nVERSION:2.0\n"), "END:VCALENDAR\n")
			if got != tt.want {
				t.Errorf("VTIMEZONE mismatch\n got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// onsets evaluates the observances of a VTIMEZONE as UTC instants, with the
// offsets they switch from and to.
type onset struct {
	at       time.Time
	from, to int
}

func parseOffset(tb testing.TB, v string) int {
	tb.Helper()
	sign := 1
	if v[0] == '-' {
		sign = -1
	}
	h, m := int(v[1]-'0')*10+int(v[2]-'0'), int(v[3]-'0')*10+int(v[4]-'0')
	return sign * (h*3600 + m*60)
}

func onsets(tb testing.TB, c *goical.Component) []onset {
	tb.Helper()
	var out []onset
	for _, ob := range c.Children {
		from := parseOffset(tb, ob.Props.Get(goical.PropTimezoneOffsetFrom).Value)
		to := parseOffset(tb, ob.Props.Get(goical.PropTimezoneOffsetTo).Value)
		dt, err := time.Parse("20060102T150405", ob.Props.Get(goical.PropDateTimeStart).Value)
		if err != nil {
			tb.Fatal(err)
		}
		if p := ob.Props.Get(goical.PropRecurrenceRule); p != nil {
			opt, err := rrule.StrToROption(p.Value)
			if err != nil {
				tb.Fatal(err)
			}
			opt.Dtstart = dt
			// UNTIL is a true UTC instant; the rule runs on local wall-clock fields.
			opt.Until = opt.Until.Add(time.Duration(from) * time.Second)
			r, err := rrule.NewRRule(*opt)
			if err != nil {
				tb.Fatal(err)
			}
			for _, w := range r.All() {
				out = append(out, onset{w.Add(-time.Duration(from) * time.Second), from, to})
			}
			continue
		}
		out = append(out, onset{dt.Add(-time.Duration(from) * time.Second), from, to})
	}
	return out
}

// TestVTimezoneMatchesZoneDatabase checks the generated component against a
// brute-force scan of the zone database: the same transitions, to the second.
func TestVTimezoneMatchesZoneDatabase(t *testing.T) {
	t.Parallel()
	zones := []string{
		"America/New_York", "America/Los_Angeles", "Europe/London", "Europe/Berlin", "Europe/Dublin",
		"Australia/Sydney", "Australia/Lord_Howe", "Pacific/Auckland", "Asia/Tokyo", "Asia/Kolkata",
		"Africa/Casablanca", "America/Sao_Paulo", "America/St_Johns", "Asia/Tehran", "UTC", "Pacific/Apia",
	}
	from, to := utc(2015, 1, 1, 0, 0), utc(2030, 1, 1, 0, 0)
	for _, name := range zones {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loc := zone(t, name)
			c, err := ical.VTimezone(loc, from, to)
			if err != nil {
				t.Fatal(err)
			}
			got := map[int64][2]int{}
			for _, o := range onsets(t, c) {
				if o.from != o.to {
					got[o.at.Unix()] = [2]int{o.from, o.to}
				}
			}
			// Brute force: an hourly scan is enough to find every change's hour,
			// then the exact second is checked by the offsets around it.
			want := 0
			prev := offsetOf(loc, from.Unix())
			for u := from.Unix() + 3600; u <= to.Unix(); u += 3600 {
				cur := offsetOf(loc, u)
				if cur == prev {
					continue
				}
				want++
				found := false
				for s := u - 3600; s < u; s++ {
					if offsetOf(loc, s) != offsetOf(loc, s+1) {
						if g, ok := got[s+1]; !ok || g != [2]int{offsetOf(loc, s), offsetOf(loc, s+1)} {
							t.Errorf("transition at %v: component has %v (present: %v)", time.Unix(s+1, 0).UTC(), g, ok)
						}
						found = true
					}
				}
				if !found {
					t.Errorf("no transition found in the hour before %v", time.Unix(u, 0).UTC())
				}
				prev = cur
			}
			if len(got) != want {
				t.Errorf("component has %d transitions, zone database %d", len(got), want)
			}
		})
	}
}

func offsetOf(loc *time.Location, unix int64) int {
	_, off := time.Unix(unix, 0).In(loc).Zone()
	return off
}

func TestVTimezoneErrors(t *testing.T) {
	t.Parallel()
	if _, err := ical.VTimezone(nil, utc(2024, 1, 1, 0, 0), utc(2025, 1, 1, 0, 0)); !errors.Is(err, ical.ErrInvalidRange) {
		t.Errorf("nil zone: %v", err)
	}
	if _, err := ical.VTimezone(time.UTC, utc(2025, 1, 1, 0, 0), utc(2024, 1, 1, 0, 0)); !errors.Is(err, ical.ErrInvalidRange) {
		t.Errorf("reversed range: %v", err)
	}
}
