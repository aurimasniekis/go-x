package health_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/health"
)

// TestConcurrentUse exercises every method from many goroutines; run it
// with -race.
func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	c := health.New(health.WithCacheTTL(0))
	c.MustAdd(health.Check{Name: "base", Required: true, Func: ok})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if i == 0 {
				c.MarkReady()
			}
			_ = c.Add(health.Check{Name: fmt.Sprintf("c%d", i), Func: func(context.Context) error { return nil }})
			for range 20 {
				c.Evaluate(t.Context())
				c.Refresh(t.Context())
				c.Snapshot()
				serve(t, c.Readiness(), http.MethodGet)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	wg.Go(func() { c.Run(ctx, 1) })
	wg.Go(func() {
		for range 50 {
			c.Snapshot()
		}
		cancel()
	})
	wg.Wait()
	c.MarkStopping()
	if s := c.Evaluate(t.Context()).Status; s != health.StatusStopping {
		t.Errorf("status = %q", s)
	}
	if n := len(c.Snapshot().Checks); n != 0 {
		t.Errorf("stopping snapshot has %d checks", n)
	}
}
