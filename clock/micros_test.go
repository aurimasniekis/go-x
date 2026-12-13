package clock_test

import (
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

func TestMicros(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		t    time.Time
		want int64
	}{
		{name: "epoch", t: time.Unix(0, 0), want: 0},
		{name: "one microsecond", t: time.Unix(0, 1000), want: 1},
		{name: "drops nanoseconds", t: time.Unix(0, 1999), want: 1},
		{name: "before epoch rounds down", t: time.Unix(-1, 999_999_500), want: -1},
		{
			name: "zone does not matter",
			t:    time.Date(2026, 1, 1, 2, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60)),
			want: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro(),
		},
		{name: "max", t: time.UnixMicro(math.MaxInt64), want: math.MaxInt64},
		{name: "min", t: time.UnixMicro(math.MinInt64), want: math.MinInt64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := clock.Micros(tt.t); got != tt.want {
				t.Errorf("Micros(%v) = %d, want %d", tt.t, got, tt.want)
			}
		})
	}
}

func TestFromMicros(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		n    int64
		want time.Time
	}{
		{name: "epoch", n: 0, want: time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)},
		{name: "negative", n: -1, want: time.Date(1969, 12, 31, 23, 59, 59, 999_999_000, time.UTC)},
		{
			name: "recent",
			n:    1_767_225_600_123_456,
			want: time.Date(2026, 1, 1, 0, 0, 0, 123_456_000, time.UTC),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := clock.FromMicros(tt.n)
			if got != tt.want {
				t.Errorf("FromMicros(%d) = %v, want %v", tt.n, got, tt.want)
			}
		})
	}
}

func FuzzMicros(f *testing.F) {
	for _, n := range []int64{0, 1, -1, 1_767_225_600_123_456, math.MaxInt64, math.MinInt64} {
		f.Add(n, int64(0))
	}

	f.Add(int64(0), int64(999))
	f.Add(int64(-1), int64(-1))

	f.Fuzz(func(t *testing.T, n, nsec int64) {
		got := clock.FromMicros(n)
		if got.Location() != time.UTC {
			t.Fatalf("FromMicros(%d) = %v, not UTC", n, got)
		}

		if back := clock.Micros(got); back != n {
			t.Fatalf("Micros(FromMicros(%d)) = %d", n, back)
		}

		// Any time within the int64 range of seconds rounds down to a
		// microsecond, and that microsecond round-trips exactly.
		tm := time.Unix(n/1_000_000, nsec)
		want := tm.Truncate(time.Microsecond).UTC()

		if back := clock.FromMicros(clock.Micros(tm)); back != want {
			t.Fatalf("FromMicros(Micros(%v)) = %v, want %v", tm, back, want)
		}
	})
}

func TestMicrosRangeEdges(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		t    time.Time
	}{
		{"documented minimum year", time.Date(-290308, 12, 31, 0, 0, 0, 0, time.UTC)},
		{"documented maximum year", time.Date(294247, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := clock.FromMicros(clock.Micros(tt.t)); !got.Equal(tt.t) {
				t.Errorf("round trip = %v, want %v", got, tt.t)
			}
		})
	}
}

func TestMicrosFixedZoneSameInstant(t *testing.T) {
	t.Parallel()

	in := time.Date(2026, 1, 1, 12, 0, 0, 123_456_789, time.FixedZone("UTC+3", 3*60*60))
	got := clock.FromMicros(clock.Micros(in))

	if !got.Equal(in.Truncate(time.Microsecond)) {
		t.Errorf("got %v, want the same instant as %v", got, in.Truncate(time.Microsecond))
	}

	if got.Location() == in.Location() {
		t.Error("result kept the input zone, want UTC")
	}
}
