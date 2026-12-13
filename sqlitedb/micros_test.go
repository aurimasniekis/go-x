package sqlitedb_test

import (
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestMicros(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		t    time.Time
		us   int64
		back time.Time
	}{
		{"epoch", time.Unix(0, 0), 0, time.Unix(0, 0).UTC()},
		{"sub-microsecond dropped", time.Date(2026, 1, 2, 3, 4, 5, 6_999_999, time.UTC), 1767323045006999, time.Date(2026, 1, 2, 3, 4, 5, 6_999_000, time.UTC)},
		{"zone converted to UTC", time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("EET", 2*3600)), 1767323045000000, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{"before epoch rounds down", time.Unix(-1, 999_999_500), -1, time.Unix(0, -1_000).UTC()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sqlitedb.Micros(tt.t); got != tt.us {
				t.Errorf("Micros = %d, want %d", got, tt.us)
			}
			got := sqlitedb.FromMicros(tt.us)
			if !got.Equal(tt.back) || got.Location() != time.UTC {
				t.Errorf("FromMicros = %v, want %v", got, tt.back)
			}
		})
	}
}

func FuzzMicrosRoundTrip(f *testing.F) {
	for _, us := range []int64{0, 1, -1, 1767323045006999, math.MaxInt64, math.MinInt64} {
		f.Add(us)
	}
	f.Fuzz(func(t *testing.T, us int64) {
		tm := sqlitedb.FromMicros(us)
		if got := sqlitedb.Micros(tm); got != us {
			t.Errorf("Micros(FromMicros(%d)) = %d", us, got)
		}
		if tm.Location() != time.UTC {
			t.Errorf("FromMicros(%d) is in %v", us, tm.Location())
		}
	})
}
