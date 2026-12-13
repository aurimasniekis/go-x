package cron_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/cron"
)

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"* * * * *", "*/5 0-6 1,15 JAN-MAR MON-FRI", "@daily", "0 0 29 2 *", "5/10 * ? * 7",
		"", "@every 1h", "TZ=UTC * * * * *", "99 * * * *", "0 0 31 2 *", "*/0 * * * *", "1-2-3 * * * *",
	} {
		f.Add(s, "America/New_York")
	}
	f.Add("30 2 * * *", "UTC")
	from := time.Date(2024, 3, 9, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, spec, tz string) {
		s, err := cron.Parse(spec, tz)
		if err != nil {
			return
		}
		prev := from
		for _, got := range s.Upcoming(from, 5) {
			if !got.After(prev) {
				t.Fatalf("%q: %v is not after %v", spec, got, prev)
			}
			prev = got
		}
		if s.Next(from).IsZero() {
			t.Fatalf("%q parsed but Next is zero", spec)
		}
	})
}
