package ratelimittest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/ratelimit/ratelimittest"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	ratelimittest.TestBackoffStore(t, func(*testing.T) ratelimit.BackoffStore {
		return ratelimit.NewMemoryStore()
	})
}
