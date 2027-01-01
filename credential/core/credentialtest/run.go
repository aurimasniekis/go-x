package credentialtest

import (
	"errors"
	"sync"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
)

// Run checks what every credential.Provider must do. newX returns a provider
// that has a secret to give.
func Run(t *testing.T, newX func(t *testing.T) credential.Provider) {
	t.Helper()
	t.Run("material", func(t *testing.T) {
		t.Parallel()
		p := newX(t)
		a, b := get(t, p, ""), get(t, p, "")
		if a.Secret.Reveal() == "" {
			t.Error("empty secret")
		}
		if a.Version != b.Version || a.Secret.Reveal() != b.Secret.Reveal() {
			t.Error("two calls without a change differ")
		}
	})
	t.Run("version is not the secret", func(t *testing.T) {
		t.Parallel()
		m := get(t, newX(t), "")
		if m.Version == m.Secret.Reveal() {
			t.Error("Version is the secret")
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		p := newX(t)
		old := get(t, p, "")
		m, err := p.Material(t.Context(), old.Version)
		switch {
		case err != nil:
			if !errors.Is(err, credential.ErrUnavailable) {
				t.Errorf("error does not wrap ErrUnavailable: %v", err)
			}
		case (m.Version == old.Version) != (m.Secret.Reveal() == old.Secret.Reveal()):
			t.Error("Version and secret did not change together")
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		t.Parallel()
		p := newX(t)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if _, err := p.Material(t.Context(), ""); err != nil {
					t.Errorf("Material: %v", err)
				}
			})
		}
		wg.Wait()
	})
}

// RunRefreshable is [Run] plus the rule for a provider that can refresh: asked
// with the version it returned, it returns a newer one or an error wrapping
// credential.ErrUnavailable. newX returns a provider that can refresh once.
func RunRefreshable(t *testing.T, newX func(t *testing.T) credential.Provider) {
	t.Helper()
	Run(t, newX)
	t.Run("refresh", func(t *testing.T) {
		t.Parallel()
		p := newX(t)
		old := get(t, p, "")
		m, err := p.Material(t.Context(), old.Version)
		if err != nil {
			t.Fatalf("Material: %v", err)
		}
		if m.Version == "" || m.Version == old.Version || m.Secret.Reveal() == old.Secret.Reveal() {
			t.Error("did not return a newer version")
		}
		if again := get(t, p, ""); again.Version != m.Version {
			t.Error("the newer version did not stay")
		}
	})
}

func get(t *testing.T, p credential.Provider, stale string) credential.Material {
	t.Helper()
	m, err := p.Material(t.Context(), stale)
	if err != nil {
		t.Fatalf("Material: %v", err)
	}
	if m.Version == "" {
		t.Fatal("empty Version")
	}
	return m
}
