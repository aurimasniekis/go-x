package memorytest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/memorytest"
)

// A backend's test runs the suite with a constructor for fresh, empty
// backends.
func Example() {
	_ = func(t *testing.T) {
		t.Helper()
		memorytest.Run(t, func(t *testing.T) memorytest.Backend {
			t.Helper()
			m := memory.NewMemory()
			return memorytest.Backend{Blobs: m, Heads: m}
		})
	}
	// Output:
}
