package backoff_test

import (
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

// FuzzDelay checks that Delay never panics and stays within [0, cap] for
// any policy, attempt and jitter draw, valid or not.
func FuzzDelay(f *testing.F) {
	f.Add(int64(0), int64(0), 0.0, 0.0, 1, 0.0)
	f.Add(int64(time.Second), int64(time.Minute), 2.0, 0.5, 10, 0.5)
	f.Add(int64(time.Hour), int64(math.MaxInt64), 10.0, 1.0, math.MaxInt, 0.9999)
	f.Add(int64(-1), int64(-1), -1.0, -1.0, -1, -1.0)
	f.Add(int64(1), int64(math.MaxInt64), math.Inf(1), math.NaN(), 2, 1.0)
	f.Fuzz(func(t *testing.T, base, maxDelay int64, factor, jitter float64, attempt int, r float64) {
		p := backoff.Policy{Base: time.Duration(base), Max: time.Duration(maxDelay), Factor: factor, Jitter: jitter}
		got := p.Delay(attempt, func() float64 { return r })

		capped := p.Max
		if capped <= 0 {
			capped = backoff.DefaultMax
		}
		if got < 0 || got > capped {
			t.Fatalf("%+v Delay(%d, %v) = %v, want within [0, %v]", p, attempt, r, got, capped)
		}
		if p.Validate() == nil && got > p.Delay(attempt, func() float64 { return 0 }) {
			t.Fatalf("%+v Delay(%d, %v) = %v exceeds the delay without jitter", p, attempt, r, got)
		}
	})
}
