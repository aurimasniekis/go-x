package keyring_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
)

// TestLoadConcurrentNewPurposes: eight processes load a new purpose each, at
// once, against one store. Each lost race makes Load start over, and every
// one of them must still succeed.
func TestLoadConcurrentNewPurposes(t *testing.T) {
	t.Parallel()
	const loaders, rounds = 8, 20
	for round := range rounds {
		st := keyring.NewMemoryStore()
		errs := make([]error, loaders)
		var wg sync.WaitGroup
		for i := range loaders {
			wg.Go(func() {
				p := keyring.Purpose(fmt.Sprintf("purpose%d", i))
				_, errs[i] = keyring.Load(t.Context(), st, wrapper(t, 1), []keyring.Purpose{p})
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: Load %d: %v", round, i, err)
			}
		}
	}
}
