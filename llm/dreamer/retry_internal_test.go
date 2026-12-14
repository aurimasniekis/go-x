package dreamer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSleepStopsOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if err := sleep(t.Context(), time.Nanosecond); err != nil {
		t.Fatalf("elapsed: %v", err)
	}
}

func TestRetryDelayWithinBounds(t *testing.T) {
	t.Parallel()
	for attempt := 1; attempt <= 2*stateRetries; attempt++ {
		for range 20 {
			if d := retryDelay(attempt); d <= 0 || d > retryMax {
				t.Fatalf("attempt %d: delay %v", attempt, d)
			}
		}
	}
}
