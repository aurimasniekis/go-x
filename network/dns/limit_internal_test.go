package dns

import (
	"testing"
	"time"
)

// take says how long a connection over the limit has to pause.
func TestTakeReportsWait(t *testing.T) {
	t.Parallel()

	now := time.Unix(0, 0)

	s, err := NewServer(Zone(nil, nil), WithRateLimit(2, 1), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}

	lim := s.newLimits()

	steps := []struct {
		name    string
		advance time.Duration
		wait    time.Duration
		ok      bool
	}{
		{"the burst", 0, 0, true},
		{"empty bucket", 0, 500 * time.Millisecond, false},
		{"partly refilled", 200 * time.Millisecond, 300 * time.Millisecond, false},
		{"refilled", 300 * time.Millisecond, 0, true},
	}
	for _, step := range steps {
		now = now.Add(step.advance)

		wait, ok := lim.take()
		if ok != step.ok || (wait-step.wait).Abs() > time.Microsecond {
			t.Errorf("%s: wait %v, ok %v", step.name, wait, ok)
		}
	}
}
