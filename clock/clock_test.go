package clock_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

var (
	_ clock.Clock = clock.Real{}
	_ clock.Clock = clock.Frozen{}
	_ clock.Clock = (*clock.Fake)(nil)
)

func TestRealNow(t *testing.T) {
	t.Parallel()

	before := time.Now()
	got := clock.System().Now()
	after := time.Now()

	if got.Location() != time.UTC {
		t.Errorf("Now().Location() = %v, want UTC", got.Location())
	}

	if got.Before(before.Truncate(time.Microsecond)) || got.After(after) {
		t.Errorf("Now() = %v, want between %v and %v", got, before, after)
	}

	if got != got.Round(0) {
		t.Errorf("Now() = %v carries a monotonic reading", got)
	}
}

func TestRealAfter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		d    time.Duration
	}{
		{name: "zero", d: 0},
		{name: "negative", d: -time.Hour},
		{name: "short", d: time.Microsecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := <-clock.Real{}.After(tt.d)
			if got.Location() != time.UTC {
				t.Errorf("After(%v) sent %v, want UTC", tt.d, got)
			}
		})
	}
}

func TestFrozen(t *testing.T) {
	t.Parallel()

	east := time.FixedZone("UTC+3", 3*60*60)
	tests := []struct {
		name string
		at   time.Time
		want time.Time
	}{
		{name: "zero value", want: time.Time{}},
		{
			name: "UTC",
			at:   time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC),
			want: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC),
		},
		{
			name: "other zone",
			at:   time.Date(2026, 1, 2, 6, 4, 5, 0, east),
			want: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		{
			name: "monotonic reading dropped",
			at:   time.Now(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := clock.Frozen{At: tt.at}
			want := tt.want
			if want.IsZero() && !tt.at.IsZero() {
				want = tt.at.Round(0).UTC()
			}

			for range 2 {
				if got := c.Now(); got != want {
					t.Errorf("Now() = %v, want %v", got, want)
				}
			}

			if got := <-c.After(0); got != want {
				t.Errorf("After(0) sent %v, want %v", got, want)
			}
		})
	}
}
