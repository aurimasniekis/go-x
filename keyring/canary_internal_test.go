package keyring

import (
	"bytes"
	"context"
	"errors"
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

// TestLoadBadCanaryContent: a canary that unwraps but has the wrong value or
// an invalid purpose list is rejected.
func TestLoadBadCanaryContent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value string
		want  error
	}{
		{"wrong value", "not the canary", ErrWrongWrapper},
		{"empty purpose", canaryValue + "\n", ErrMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			w, err := NewLocalWrapper(bytes.Repeat([]byte{1}, KEKSize))
			if err != nil {
				t.Fatal(err)
			}
			wrapped, err := w.Wrap(ctx, []byte(tt.value), []byte(domainCanary))
			if err != nil {
				t.Fatal(err)
			}
			st := NewMemoryStore()
			if err := st.PutCanary(ctx, Canary{WrapperID: w.ID(), Wrapped: wrapped}, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(ctx, st, w, []Purpose{"alpha"}); !errors.Is(err, tt.want) {
				t.Errorf("Load = %v, want %v", err, tt.want)
			}
		})
	}
}

// secondKeysFails fails the second Keys call, the re-read after the canary
// was written.
type secondKeysFails struct {
	*MemoryStore
	calls int
}

var errSecondKeys = errors.New("second Keys failed")

func (s *secondKeysFails) Keys(ctx context.Context) ([]Key, error) {
	s.calls++
	if s.calls == 2 {
		return nil, errSecondKeys
	}
	return s.MemoryStore.Keys(ctx)
}

func TestLoadRereadKeysError(t *testing.T) {
	t.Parallel()
	w, err := NewLocalWrapper(bytes.Repeat([]byte{1}, KEKSize))
	if err != nil {
		t.Fatal(err)
	}
	st := &secondKeysFails{MemoryStore: NewMemoryStore()}
	if _, err := Load(t.Context(), st, w, []Purpose{"alpha"}); !errors.Is(err, errSecondKeys) {
		t.Errorf("Load = %v, want the store error", err)
	}
}
