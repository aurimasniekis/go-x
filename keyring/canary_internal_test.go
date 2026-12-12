package keyring

import (
	"bytes"
	"slices"
	"testing"
)

// TestLoadUpgradesLegacyCanary: a canary written before it recorded purposes
// (the bare value) still loads and is rewritten with the purpose list.
func TestLoadUpgradesLegacyCanary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := NewMemoryStore()
	w, err := NewLocalWrapper(bytes.Repeat([]byte{1}, KEKSize))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, st, w, []Purpose{"alpha"}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	wrapped, err := w.Wrap(ctx, []byte(canaryValue), []byte(domainCanary))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutCanary(ctx, Canary{WrapperID: w.ID(), Wrapped: wrapped}, w.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, st, w, []Purpose{"alpha"}); err != nil {
		t.Fatalf("Load with a legacy canary: %v", err)
	}
	c, err := st.Canary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := checkCanary(ctx, w, c)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Purpose{"alpha"}; !slices.Equal(got, want) {
		t.Errorf("canary purposes = %v, want %v", got, want)
	}
}
