package cron_test

import (
	"errors"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/aurimasniekis/go-x/cron"
)

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustParse(t *testing.T, spec, tz string) cron.Schedule {
	t.Helper()
	s, err := cron.Parse(spec, tz)
	if err != nil {
		t.Fatalf("Parse(%q, %q): %v", spec, tz, err)
	}
	return s
}

// formatAll renders instants with their offsets so zone mistakes show up.
func formatAll(in []time.Time) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = v.Format(time.RFC3339)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestUpcomingDST(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, spec, tz, from string
		n                    int
		want                 []string
	}{
		{
			"new york gap fixed time", "30 2 * * *", "America/New_York", "2024-03-09T12:00:00-05:00", 3,
			[]string{"2024-03-10T03:00:00-04:00", "2024-03-11T02:30:00-04:00", "2024-03-12T02:30:00-04:00"},
		},
		{
			"new york gap hourly", "0 * * * *", "America/New_York", "2024-03-10T00:30:00-05:00", 4,
			[]string{"2024-03-10T01:00:00-05:00", "2024-03-10T03:00:00-04:00", "2024-03-10T04:00:00-04:00", "2024-03-10T05:00:00-04:00"},
		},
		{
			"new york gap half hourly", "*/30 * * * *", "America/New_York", "2024-03-10T01:00:00-05:00", 3,
			[]string{"2024-03-10T01:30:00-05:00", "2024-03-10T03:00:00-04:00", "2024-03-10T03:30:00-04:00"},
		},
		{
			"new york overlap fixed time", "30 1 * * *", "America/New_York", "2024-11-02T12:00:00-04:00", 3,
			[]string{"2024-11-03T01:30:00-04:00", "2024-11-04T01:30:00-05:00", "2024-11-05T01:30:00-05:00"},
		},
		{
			"new york overlap hourly", "0 * * * *", "America/New_York", "2024-11-03T00:30:00-04:00", 4,
			[]string{"2024-11-03T01:00:00-04:00", "2024-11-03T02:00:00-05:00", "2024-11-03T03:00:00-05:00", "2024-11-03T04:00:00-05:00"},
		},
		{
			"new york overlap from first pass", "30 1 * * *", "America/New_York", "2024-11-03T01:45:00-04:00", 1,
			[]string{"2024-11-04T01:30:00-05:00"},
		},
		{
			"new york overlap from second pass", "30 1 * * *", "America/New_York", "2024-11-03T01:15:00-05:00", 1,
			[]string{"2024-11-04T01:30:00-05:00"},
		},
		{
			"vilnius gap", "30 3 * * *", "Europe/Vilnius", "2024-03-30T12:00:00+02:00", 2,
			[]string{"2024-03-31T04:00:00+03:00", "2024-04-01T03:30:00+03:00"},
		},
		{
			"vilnius overlap", "30 3 * * *", "Europe/Vilnius", "2024-10-26T12:00:00+03:00", 2,
			[]string{"2024-10-27T03:30:00+03:00", "2024-10-28T03:30:00+02:00"},
		},
		{
			"lord howe half hour gap", "15 2 * * *", "Australia/Lord_Howe", "2024-10-05T12:00:00+10:30", 2,
			[]string{"2024-10-06T02:30:00+11:00", "2024-10-07T02:15:00+11:00"},
		},
		{
			"lord howe half hour overlap", "45 1 * * *", "Australia/Lord_Howe", "2024-04-06T12:00:00+11:00", 2,
			[]string{"2024-04-07T01:45:00+11:00", "2024-04-08T01:45:00+10:30"},
		},
		{
			"no dst zone", "0 9 * * *", "Asia/Kolkata", "2024-03-10T00:00:00+05:30", 2,
			[]string{"2024-03-10T09:00:00+05:30", "2024-03-11T09:00:00+05:30"},
		},
		{
			"utc default", "0 9 * * 1-5", "", "2024-03-08T10:00:00Z", 2,
			[]string{"2024-03-11T09:00:00Z", "2024-03-12T09:00:00Z"},
		},
		{
			"input in other zone", "0 9 * * *", "Europe/Vilnius", "2024-03-10T06:30:00Z", 1,
			[]string{"2024-03-10T09:00:00+02:00"},
		},
		{
			"leap day", "0 0 29 2 *", "UTC", "2024-03-01T00:00:00Z", 1,
			[]string{"2028-02-29T00:00:00Z"},
		},
		{
			"dom or dow", "0 0 13 * 5", "UTC", "2024-09-01T00:00:00Z", 3,
			[]string{"2024-09-06T00:00:00Z", "2024-09-13T00:00:00Z", "2024-09-20T00:00:00Z"},
		},
		{
			"names and macros", "@weekly", "UTC", "2024-03-06T00:00:00Z", 1,
			[]string{"2024-03-10T00:00:00Z"},
		},
		{
			"month names and sunday as 7", "0 12 1-7 MAR-APR 7", "UTC", "2024-03-01T00:00:00Z", 2,
			[]string{"2024-03-01T12:00:00Z", "2024-03-02T12:00:00Z"},
		},
		{
			"step from start", "5/20 * * * *", "UTC", "2024-01-01T00:00:00Z", 3,
			[]string{"2024-01-01T00:05:00Z", "2024-01-01T00:25:00Z", "2024-01-01T00:45:00Z"},
		},
		{
			"seconds are ignored", "* * * * *", "UTC", "2024-01-01T00:00:30Z", 1,
			[]string{"2024-01-01T00:01:00Z"},
		},
		{"zero n", "* * * * *", "UTC", "2024-01-01T00:00:00Z", 0, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := mustParse(t, tt.spec, tt.tz)
			got := formatAll(s.Upcoming(ts(t, tt.from), tt.n))
			if !equal(got, tt.want) {
				t.Fatalf("Upcoming = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, spec, tz string
		want           error
	}{
		{"empty", "", "UTC", cron.ErrInvalidSpec},
		{"too few fields", "* * * *", "UTC", cron.ErrInvalidSpec},
		{"too many fields", "0 * * * * *", "UTC", cron.ErrInvalidSpec},
		{"out of range", "60 * * * *", "UTC", cron.ErrInvalidSpec},
		{"hour out of range", "0 24 * * *", "UTC", cron.ErrInvalidSpec},
		{"dom zero", "0 0 0 * *", "UTC", cron.ErrInvalidSpec},
		{"backwards", "0 0 * * 5-1", "UTC", cron.ErrInvalidSpec},
		{"bad step", "*/0 * * * *", "UTC", cron.ErrInvalidSpec},
		{"signed step", "*/+1 * * * *", "UTC", cron.ErrInvalidSpec},
		{"bad name", "0 0 * FOO *", "UTC", cron.ErrInvalidSpec},
		{"negative", "-1 * * * *", "UTC", cron.ErrInvalidSpec},
		{"empty item", "1,,2 * * * *", "UTC", cron.ErrInvalidSpec},
		{"never fires", "0 0 31 2 *", "UTC", cron.ErrInvalidSpec},
		{"tz prefix", "TZ=UTC 0 0 * * *", "UTC", cron.ErrInvalidSpec},
		{"cron tz prefix", "CRON_TZ=UTC 0 0 * * *", "UTC", cron.ErrInvalidSpec},
		{"every macro", "@every 1h", "UTC", cron.ErrInvalidSpec},
		{"unknown macro", "@sometimes", "UTC", cron.ErrInvalidSpec},
		{"reboot", "@reboot", "UTC", cron.ErrInvalidSpec},
		{"upper every", "@EVERY 1h", "UTC", cron.ErrInvalidSpec},
		{"lower tz prefix", "tz=UTC 0 0 * * *", "UTC", cron.ErrInvalidSpec},
		{"bad zone", "* * * * *", "Mars/Olympus", cron.ErrInvalidZone},
		{"local zone", "* * * * *", "Local", cron.ErrInvalidZone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := cron.Parse(tt.spec, tt.tz)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Parse(%q, %q) error = %v, want %v", tt.spec, tt.tz, err, tt.want)
			}
		})
	}
}

func TestEvery(t *testing.T) {
	t.Parallel()
	anchor := ts(t, "2024-03-09T09:00:00-05:00")
	s, err := cron.Every(24*time.Hour, anchor, "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, from, want string
	}{
		{"before anchor", "2024-03-01T00:00:00Z", "2024-03-09T09:00:00-05:00"},
		{"at anchor", "2024-03-09T09:00:00-05:00", "2024-03-10T10:00:00-04:00"},
		{"across dst stays elapsed", "2024-03-10T10:00:00-04:00", "2024-03-11T10:00:00-04:00"},
		{"mid interval", "2024-03-09T20:00:00-05:00", "2024-03-10T10:00:00-04:00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := s.Next(ts(t, tt.from)).Format(time.RFC3339); got != tt.want {
				t.Fatalf("Next = %s, want %s", got, tt.want)
			}
		})
	}
	if got := s.String(); got != "@every 24h0m0s" {
		t.Fatalf("String = %q", got)
	}
	if s.Location().String() != "America/New_York" {
		t.Fatalf("Location = %v", s.Location())
	}
}

func TestEveryErrors(t *testing.T) {
	t.Parallel()
	now := ts(t, "2024-01-01T00:00:00Z")
	if _, err := cron.Every(time.Millisecond, now, "UTC"); !errors.Is(err, cron.ErrInvalidInterval) {
		t.Fatalf("short interval: %v", err)
	}
	if _, err := cron.Every(0, now, "UTC"); !errors.Is(err, cron.ErrInvalidInterval) {
		t.Fatalf("zero interval: %v", err)
	}
	if _, err := cron.Every(time.Hour, now, "Nope/Nope"); !errors.Is(err, cron.ErrInvalidZone) {
		t.Fatalf("bad zone: %v", err)
	}
	s, err := cron.Every(time.Second, now, "")
	if err != nil {
		t.Fatal(err)
	}
	far := time.Unix(1<<62, 0)
	if got := s.Next(far); !got.Equal(far.Add(time.Second)) {
		t.Fatalf("far Next = %v, want one second later", got)
	}
}

func TestZeroSchedule(t *testing.T) {
	t.Parallel()
	var s cron.Schedule
	now := ts(t, "2024-01-01T00:00:00Z")
	if got := s.Next(now); !got.IsZero() {
		t.Fatalf("Next = %v", got)
	}
	if got := s.Upcoming(now, 3); len(got) != 0 {
		t.Fatalf("Upcoming = %v", got)
	}
	if s.String() != "" || s.Location() != nil {
		t.Fatal("zero schedule has a spec or location")
	}
}

func TestMissed(t *testing.T) {
	t.Parallel()
	hourly := mustParse(t, "0 * * * *", "UTC")
	ny := mustParse(t, "30 2 * * *", "America/New_York")
	every, err := cron.Every(time.Hour, ts(t, "2024-01-01T00:00:00Z"), "UTC")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		p         cron.Policy
		s         cron.Schedule
		last, now string
		want      []string
	}{
		{"skip", cron.Skip, hourly, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z", nil},
		{"zero policy is skip", cron.Policy(0), hourly, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z", nil},
		{"once", cron.Once, hourly, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z", []string{"2024-01-01T13:00:00Z"}},
		{
			"catch up 2", cron.CatchUp(2), hourly, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z",
			[]string{"2024-01-01T12:00:00Z", "2024-01-01T13:00:00Z"},
		},
		{
			"catch up more than missed", cron.CatchUp(10), hourly, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z",
			[]string{"2024-01-01T11:00:00Z", "2024-01-01T12:00:00Z", "2024-01-01T13:00:00Z"},
		},
		{
			"catch up ring wraps", cron.CatchUp(3), hourly, "2024-01-01T00:00:00Z", "2024-01-01T10:00:00Z",
			[]string{"2024-01-01T08:00:00Z", "2024-01-01T09:00:00Z", "2024-01-01T10:00:00Z"},
		},
		{"now is inclusive", cron.Once, hourly, "2024-01-01T10:00:00Z", "2024-01-01T11:00:00Z", []string{"2024-01-01T11:00:00Z"}},
		{"nothing missed", cron.CatchUp(3), hourly, "2024-01-01T10:00:00Z", "2024-01-01T10:59:00Z", nil},
		{"now before last", cron.Once, hourly, "2024-01-01T10:00:00Z", "2024-01-01T09:00:00Z", nil},
		{"catch up zero is skip", cron.CatchUp(0), hourly, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z", nil},
		{
			"interval schedule", cron.CatchUp(2), every, "2024-01-01T00:00:00Z", "2024-01-01T05:10:00Z",
			[]string{"2024-01-01T04:00:00Z", "2024-01-01T05:00:00Z"},
		},
		{
			"dst gap is one occurrence", cron.CatchUp(5), ny, "2024-03-08T02:30:00-05:00", "2024-03-11T12:00:00-04:00",
			[]string{"2024-03-09T02:30:00-05:00", "2024-03-10T03:00:00-04:00", "2024-03-11T02:30:00-04:00"},
		},
		{
			"dst overlap is one occurrence", cron.CatchUp(5), mustParse(t, "30 1 * * *", "America/New_York"),
			"2024-11-02T01:30:00-04:00", "2024-11-04T12:00:00-05:00",
			[]string{"2024-11-03T01:30:00-04:00", "2024-11-04T01:30:00-05:00"},
		},
		{"zero schedule", cron.Once, cron.Schedule{}, "2024-01-01T10:00:00Z", "2024-01-01T13:30:00Z", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := formatAll(cron.Missed(tt.p, ts(t, tt.last), ts(t, tt.now), tt.s))
			if !equal(got, tt.want) {
				t.Fatalf("Missed = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMissedLongOutage(t *testing.T) {
	t.Parallel()
	every, err := cron.Every(time.Second, ts(t, "2024-01-01T00:00:00Z"), "UTC")
	if err != nil {
		t.Fatal(err)
	}
	last := ts(t, "2024-01-01T00:00:00Z")
	now := last.Add(time.Duration(cron.MaxScan*3+10) * time.Second)
	got := cron.Missed(cron.CatchUp(2), last, now, every)
	want := []time.Time{now.Add(-time.Second), now}
	if len(got) != 2 || !got[0].Equal(want[0]) || !got[1].Equal(want[1]) {
		t.Fatalf("Missed = %v, want %v", got, want)
	}
	// Recording the handled run as last leaves nothing stale behind.
	if again := cron.Missed(cron.Once, got[1], now, every); again != nil {
		t.Fatalf("second Missed = %v, want nil", again)
	}
}

func TestMissedLongOutageCron(t *testing.T) {
	t.Parallel()
	s := mustParse(t, "* * * * *", "America/New_York")
	last := ts(t, "2020-01-01T00:00:00Z")
	now := ts(t, "2024-01-01T00:00:30Z")
	got := cron.Missed(cron.Once, last, now, s)
	if len(got) != 1 || !got[0].Equal(ts(t, "2024-01-01T00:00:00Z")) {
		t.Fatalf("Missed = %v, want the minute before now", got)
	}
	sparse := mustParse(t, "0 0 1 1 *", "UTC")
	got = cron.Missed(cron.CatchUp(10), ts(t, "2000-01-01T00:00:00Z"), now, sparse)
	if len(got) != 10 || !got[9].Equal(ts(t, "2024-01-01T00:00:00Z")) || !got[0].Equal(ts(t, "2015-01-01T00:00:00Z")) {
		t.Fatalf("Missed = %v", got)
	}
}

func TestParseHugeStep(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"59/9223372036854775807 * * * *", "58/9223372036854775806 * * * *"} {
		s := mustParse(t, spec, "UTC")
		got := s.Upcoming(ts(t, "2024-01-01T00:00:00Z"), 2)
		mm := spec[:2]
		want := []string{"2024-01-01T00:" + mm + ":00Z", "2024-01-01T01:" + mm + ":00Z"}
		if !equal(formatAll(got), want) {
			t.Fatalf("%s = %v, want %v", spec, formatAll(got), want)
		}
	}
}

func TestParseMonSun(t *testing.T) {
	t.Parallel()
	s := mustParse(t, "0 0 * * mon-sun", "UTC")
	got := s.Upcoming(ts(t, "2023-12-31T12:00:00Z"), 7)
	if len(got) != 7 || !got[6].Equal(ts(t, "2024-01-07T00:00:00Z")) {
		t.Fatalf("got %v", formatAll(got))
	}
}

func TestEveryFarAnchor(t *testing.T) {
	t.Parallel()
	for _, anchor := range []time.Time{{}, ts(t, "3024-01-01T00:00:00Z")} {
		s, err := cron.Every(time.Hour, anchor, "UTC")
		if err != nil {
			t.Fatal(err)
		}
		from := ts(t, "2024-01-01T00:30:00Z")
		want := ts(t, "2024-01-01T01:00:00Z")
		if anchor.Year() > 2024 {
			want = anchor
		}
		if got := s.Next(from); !got.Equal(want) {
			t.Fatalf("anchor %v: Next = %v, want %v", anchor, got, want)
		}
	}
}

func TestMissedVeryOldLast(t *testing.T) {
	t.Parallel()
	now := ts(t, "2026-12-14T00:00:00Z")
	yearly := mustParse(t, "0 0 1 1 *", "UTC")
	minutely := mustParse(t, "* * * * *", "UTC")
	every, err := cron.Every(time.Second, ts(t, "2020-01-01T00:00:00Z"), "UTC")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		s    cron.Schedule
		last time.Time
		p    cron.Policy
		want []string
	}{
		{"zero yearly once", yearly, time.Time{}, cron.Once, []string{"2026-01-01T00:00:00Z"}},
		{"zero yearly catchup3", yearly, time.Time{}, cron.CatchUp(3), []string{"2024-01-01T00:00:00Z", "2025-01-01T00:00:00Z", "2026-01-01T00:00:00Z"}},
		{"500y yearly once", yearly, now.AddDate(-500, 0, 0), cron.Once, []string{"2026-01-01T00:00:00Z"}},
		{"500y yearly catchup3", yearly, now.AddDate(-500, 0, 0), cron.CatchUp(3), []string{"2024-01-01T00:00:00Z", "2025-01-01T00:00:00Z", "2026-01-01T00:00:00Z"}},
		{"zero minutely once", minutely, time.Time{}, cron.Once, []string{"2026-12-14T00:00:00Z"}},
		{"zero minutely catchup3", minutely, time.Time{}, cron.CatchUp(3), []string{"2026-12-13T23:58:00Z", "2026-12-13T23:59:00Z", "2026-12-14T00:00:00Z"}},
		{"500y minutely catchup3", minutely, now.AddDate(-500, 0, 0), cron.CatchUp(3), []string{"2026-12-13T23:58:00Z", "2026-12-13T23:59:00Z", "2026-12-14T00:00:00Z"}},
		{"zero every-second once", every, time.Time{}, cron.Once, []string{"2026-12-14T00:00:00Z"}},
		{"500y every-second catchup2", every, now.AddDate(-500, 0, 0), cron.CatchUp(2), []string{"2026-12-13T23:59:59Z", "2026-12-14T00:00:00Z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := formatAll(cron.Missed(tt.p, tt.last, now, tt.s))
			if !equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPolicyString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		p    cron.Policy
		want string
	}{
		{cron.Skip, "skip"}, {cron.Once, "once"}, {cron.CatchUp(1), "once"}, {cron.CatchUp(4), "catch_up(4)"}, {cron.CatchUp(-2), "skip"},
	}
	for _, tt := range tests {
		if got := tt.p.String(); got != tt.want {
			t.Errorf("%d.String() = %q, want %q", int(tt.p), got, tt.want)
		}
	}
}

func TestUpcomingMonotonic(t *testing.T) {
	t.Parallel()
	zones := []string{"America/New_York", "Europe/Vilnius", "Australia/Lord_Howe", "UTC"}
	specs := []string{"*/7 * * * *", "0 * * * *", "30 1,2,3 * * *", "0 0 * * 0", "15 2 * * *"}
	for _, z := range zones {
		for _, spec := range specs {
			s := mustParse(t, spec, z)
			got := s.Upcoming(ts(t, "2024-01-01T00:00:00Z"), 3000)
			for i := 1; i < len(got); i++ {
				if !got[i].After(got[i-1]) {
					t.Fatalf("%s in %s: %v not after %v", spec, z, got[i], got[i-1])
				}
			}
		}
	}
}
