package keyring_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/keyring"
)

func TestMemoryStoreCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var st keyring.MemoryStore // the zero value is usable
	calls := map[string]error{}
	_, calls["Keys"] = st.Keys(ctx)
	calls["CreateKey"] = st.CreateKey(ctx, keyring.Key{Purpose: "field", Version: 1})
	calls["RetireKey"] = st.RetireKey(ctx, "field", 1, time.Unix(1, 0))
	calls["RewrapKey"] = st.RewrapKey(ctx, "field", 1, "a", "b", nil)
	_, calls["Canary"] = st.Canary(ctx)
	calls["PutCanary"] = st.PutCanary(ctx, keyring.Canary{}, "")
	for name, err := range calls {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err = %v, want context.Canceled", name, err)
		}
	}
	if keys, err := st.Keys(t.Context()); err != nil || len(keys) != 0 {
		t.Errorf("a canceled call changed the store: %d keys, %v", len(keys), err)
	}
}

// failStore fails one method with errStore.
type failStore struct {
	*keyring.MemoryStore
	fail string
}

var errStore = errors.New("store down")

func (s failStore) Keys(ctx context.Context) ([]keyring.Key, error) {
	if s.fail == "Keys" {
		return nil, errStore
	}
	return s.MemoryStore.Keys(ctx)
}

func (s failStore) Canary(ctx context.Context) (keyring.Canary, error) {
	if s.fail == "Canary" {
		return keyring.Canary{}, errStore
	}
	return s.MemoryStore.Canary(ctx)
}

func (s failStore) RetireKey(ctx context.Context, p keyring.Purpose, v uint32, at time.Time) error {
	if s.fail == "RetireKey" {
		return errStore
	}
	return s.MemoryStore.RetireKey(ctx, p, v, at)
}

func (s failStore) PutCanary(ctx context.Context, c keyring.Canary, from string) error {
	if s.fail == "PutCanary" {
		return errStore
	}
	return s.MemoryStore.PutCanary(ctx, c, from)
}

func TestStoreErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, method := range []string{"Keys", "Canary", "PutCanary"} {
		st := failStore{MemoryStore: keyring.NewMemoryStore(), fail: method}
		if _, err := keyring.Load(ctx, st, wrapper(t, 1), []keyring.Purpose{"field"}); !errors.Is(err, errStore) {
			t.Errorf("Load with %s failing: err = %v, want the store error", method, err)
		}
	}
	for _, method := range []string{"Keys", "Canary"} {
		mem := keyring.NewMemoryStore()
		load(t, mem, "field")
		st := failStore{MemoryStore: mem, fail: method}
		if _, err := keyring.RotateWrapper(ctx, st, wrapper(t, 1), wrapper(t, 2)); !errors.Is(err, errStore) {
			t.Errorf("RotateWrapper with %s failing: err = %v, want the store error", method, err)
		}
	}
	mem := keyring.NewMemoryStore()
	load(t, mem, "field")
	kr, err := keyring.Load(ctx, failStore{MemoryStore: mem, fail: "RetireKey"}, wrapper(t, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Rotate(ctx, "field"); err != nil {
		t.Fatal(err)
	}
	if err := kr.Retire(ctx, "field", 1); !errors.Is(err, errStore) {
		t.Errorf("Retire with the store failing: err = %v", err)
	}
	if got := kr.Status()[0].Versions; len(got) != 2 {
		t.Errorf("a failed Retire forgot the key: versions %v", got)
	}
}
