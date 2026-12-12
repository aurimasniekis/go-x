package backoff_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

func BenchmarkDelay(b *testing.B) {
	p := backoff.Policy{Base: 100 * time.Millisecond, Max: time.Minute, Jitter: 0.5}
	for b.Loop() {
		_ = p.Delay(7, nil)
	}
}
