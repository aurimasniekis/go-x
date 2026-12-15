package sqlitedb_test

import (
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestMillis(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		t    time.Time
		ms   int64
		back time.Time
	}{
		{"epoch", time.Unix(0, 0), 0, time.Unix(0, 0).UTC()},
		{"sub-millisecond dropped", time.Date(2026, 1, 2, 3, 4, 5, 6_999_999, time.UTC), 1767323045006, time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC)},
		{"zone converted to UTC", time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("EET", 2*3600)), 1767323045000, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{"before epoch rounds down", time.Unix(-1, 999_999_500), -1, time.Unix(0, -1_000_000).UTC()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sqlitedb.Millis(tt.t); got != tt.ms {
				t.Errorf("Millis = %d, want %d", got, tt.ms)
			}
			got := sqlitedb.FromMillis(tt.ms)
			if !got.Equal(tt.back) || got.Location() != time.UTC {
				t.Errorf("FromMillis = %v, want %v", got, tt.back)
			}
		})
	}
}

func FuzzMillisRoundTrip(f *testing.F) {
	for _, ms := range []int64{0, 1, -1, 1767323045006, math.MaxInt64, math.MinInt64} {
		f.Add(ms)
	}
	f.Fuzz(func(t *testing.T, ms int64) {
		tm := sqlitedb.FromMillis(ms)
		if got := sqlitedb.Millis(tm); got != ms {
			t.Errorf("Millis(FromMillis(%d)) = %d", ms, got)
		}
		if tm.Location() != time.UTC {
			t.Errorf("FromMillis(%d) is in %v", ms, tm.Location())
		}
	})
}
