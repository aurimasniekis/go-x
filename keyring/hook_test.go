package keyring_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
)

// hookStore runs hook once, at the point named by when: after the first read
// of the canary or of the keys ("read"), or before the first PutCanary
// ("put"). The hook typically runs another Load on the underlying store.
type hookStore struct {
	*keyring.MemoryStore
	when string
	hook func()
	once sync.Once
}

func (s *hookStore) fire(when string) {
	if s.when == when {
		s.once.Do(s.hook)
	}
}

func (s *hookStore) Keys(ctx context.Context) ([]keyring.Key, error) {
	keys, err := s.MemoryStore.Keys(ctx)
	s.fire("read")
	return keys, err
}

func (s *hookStore) Canary(ctx context.Context) (keyring.Canary, error) {
	c, err := s.MemoryStore.Canary(ctx)
	s.fire("read")
	return c, err
}

func (s *hookStore) PutCanary(ctx context.Context, c keyring.Canary, from string) error {
	s.fire("put")
	return s.MemoryStore.PutCanary(ctx, c, from)
}

// TestLoadConcurrentPurposeAdded: another Load adds a purpose between this
// Load's two reads; that must not look like lost keys.
func TestLoadConcurrentPurposeAdded(t *testing.T) {
	t.Parallel()
	mem := keyring.NewMemoryStore()
	load(t, mem, "alpha")
	st := &hookStore{MemoryStore: mem, when: "read", hook: func() { load(t, mem, "alpha", "beta") }}
	if _, err := keyring.Load(t.Context(), st, wrapper(t, 1), []keyring.Purpose{"alpha"}); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

// TestLoadConcurrentCanaryOverwrite: a concurrent Load's canary update is
// overwritten; the lost purpose must still be recorded afterwards, so losing
// its rows is detected.
func TestLoadConcurrentCanaryOverwrite(t *testing.T) {
	t.Parallel()
	mem := keyring.NewMemoryStore()
	load(t, mem, "alpha")
	st := &hookStore{MemoryStore: mem, when: "put", hook: func() { load(t, mem, "alpha", "beta") }}
	if _, err := keyring.Load(t.Context(), st, wrapper(t, 1), []keyring.Purpose{"alpha", "gamma"}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	keys, err := mem.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, err := mem.Canary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	lost := keyring.NewMemoryStore()
	for _, k := range keys {
		if k.Purpose != "beta" {
			if err := lost.CreateKey(t.Context(), k); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := lost.PutCanary(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	_, err = keyring.Load(t.Context(), lost, wrapper(t, 1), []keyring.Purpose{"alpha", "beta"})
	if !errors.Is(err, keyring.ErrKeysMissing) {
		t.Errorf("Load after losing beta = %v, want ErrKeysMissing", err)
	}
}
