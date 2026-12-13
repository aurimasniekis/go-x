package ratelimit_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// TestConcurrentUse exercises every concurrency-safe type from many
// goroutines; run it with -race.
func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	clk := newClock()
	bucket := ratelimit.NewBucket(100, 10, ratelimit.WithClock(clk.Now), ratelimit.WithMaxKeys(8), ratelimit.WithCeiling(1000, 50))
	window := ratelimit.NewWindow(5, time.Second, ratelimit.WithClock(clk.Now), ratelimit.WithMaxKeys(8))
	store := ratelimit.NewMemoryStore()
	backoff := ratelimit.NewBackoff(store, ratelimit.WithClock(clk.Now))
	var locks ratelimit.Locks
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range 200 {
				key := fmt.Sprintf("k%d", (g*7+i)%20)
				bucket.Allow(key)
				if refund, _, ok := bucket.Reserve(key); ok && i%2 == 0 {
					refund()
				}
				window.Allow(key)
				_, _, _ = backoff.Blocked(t.Context(), key)
				_ = backoff.Fail(t.Context(), key)
				if a, err := backoff.Attempt(t.Context(), key, "shared"); err == nil && a.Allowed {
					if i%3 == 0 {
						_ = a.Succeed(t.Context(), key)
					} else {
						_ = a.Fail(t.Context())
					}
				}
				if i%10 == 0 {
					_ = backoff.Reset(t.Context(), key)
					store.Prune(clk.Now().Add(-time.Hour))
				}
				if unlock, err := locks.Lock(t.Context(), key); err == nil {
					unlock()
				}
				clk.Advance(time.Millisecond)
			}
		})
	}
	wg.Wait()
}
