package ratelimittest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/ratelimit/ratelimittest"
)

// ExampleTestBackoffTxStore checks a store's transactional path. Pass a
// querier that talks to your test database; an in-memory store takes a
// FakeQuerier, which fails the check if the store uses it.
func ExampleTestBackoffTxStore() {
	var t testing.T // in a real test, the *testing.T of the test function
	_ = func() {
		ratelimittest.TestBackoffTxStore(&t,
			func(*testing.T) ratelimit.TxStore { return ratelimit.NewMemoryStore() },
			func(*testing.T) ratelimit.Querier { return &ratelimittest.FakeQuerier{} })
	}
	fmt.Println("see ratelimittest_test.go")
	// Output: see ratelimittest_test.go
}
