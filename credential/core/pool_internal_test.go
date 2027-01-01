package credential

import (
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// Two brokers that bind one pool at the same instant: only one gets it. The
// goroutines are released together, closer than New can be made to start.
func TestBindPoolsAtOnce(t *testing.T) {
	t.Parallel()
	for round := range 20000 {
		p := &Pool{}
		var ready atomic.Int32
		var won [2]bool
		var wg sync.WaitGroup
		for i := range won {
			bindings := []Binding{{Tenant: strconv.Itoa(i), Pool: p}}
			wg.Go(func() {
				ready.Add(1)
				for ready.Load() < int32(len(won)) {
					runtime.Gosched()
				}
				won[i] = bindPools(bindings, true) < 0
			})
		}
		wg.Wait()
		if won[0] == won[1] {
			t.Fatalf("round %d: won %v", round, won)
		}
	}
}
