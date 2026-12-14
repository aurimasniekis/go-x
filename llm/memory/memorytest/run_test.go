package memorytest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/memorytest"
)

func TestRunMemory(t *testing.T) {
	t.Parallel()
	memorytest.Run(t, func(t *testing.T) memorytest.Backend {
		t.Helper()
		m := memory.NewMemory()
		return memorytest.Backend{Blobs: m, Heads: m}
	})
}
