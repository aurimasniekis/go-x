package catest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/pki/ca"
)

// Run checks that a ca.Store keeps its contract. newStore must return a new,
// empty store on every call and release it with t.Cleanup.
func Run(t *testing.T, newStore func(t *testing.T) ca.Store) {
	t.Helper()

	save := func(t *testing.T, s ca.Store, domain, doc string, have int64) {
		t.Helper()
		if err := s.Save(t.Context(), domain, []byte(doc), have); err != nil {
			t.Fatalf("Save(%q, %d): %v", domain, have, err)
		}
	}
	load := func(t *testing.T, s ca.Store, domain string) (string, int64) {
		t.Helper()
		doc, version, err := s.Load(t.Context(), domain)
		if err != nil {
			t.Fatalf("Load(%q): %v", domain, err)
		}
		return string(doc), version
	}

	t.Run("Empty", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		if doc, version := load(t, s, "none"); doc != "" || version != 0 {
			t.Errorf("Load of an unknown domain = %q, %d, want empty, 0", doc, version)
		}
		domains, err := s.Domains(t.Context())
		if err != nil || len(domains) != 0 {
			t.Errorf("Domains = %q, %v, want none", domains, err)
		}
	})

	t.Run("CompareAndSwap", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		if err := s.Save(t.Context(), "d", []byte("x"), 1); !errors.Is(err, ca.ErrConflict) {
			t.Fatalf("Save of a new domain with have 1 = %v, want ErrConflict", err)
		}
		save(t, s, "d", "one", 0)
		doc, first := load(t, s, "d")
		if doc != "one" || first <= 0 {
			t.Fatalf("Load = %q, %d", doc, first)
		}
		save(t, s, "d", "two", first)
		doc, second := load(t, s, "d")
		if doc != "two" || second <= first {
			t.Fatalf("Load = %q, %d, want two with a higher version than %d", doc, second, first)
		}
		for _, have := range []int64{0, first, second + 1} {
			if err := s.Save(t.Context(), "d", []byte("lost"), have); !errors.Is(err, ca.ErrConflict) {
				t.Errorf("Save with have %d = %v, want ErrConflict", have, err)
			}
		}
		if doc, version := load(t, s, "d"); doc != "two" || version != second {
			t.Errorf("after refused saves Load = %q, %d", doc, version)
		}
	})

	t.Run("Domains", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		// Names that differ only in case or look like paths stay apart.
		want := []string{"../up", "Tenant", "tenant", "a/b", "ünïcode", strings.Repeat("x", 100)}
		for _, d := range want {
			save(t, s, d, "doc of "+d, 0)
		}
		got, err := s.Domains(t.Context())
		if err != nil {
			t.Fatalf("Domains: %v", err)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("Domains = %q, want %q", got, want)
		}
		for _, d := range want {
			if doc, _ := load(t, s, d); doc != "doc of "+d {
				t.Errorf("Load(%q) = %q", d, doc)
			}
		}
	})

	t.Run("Copies", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		doc := []byte("keep")
		if err := s.Save(t.Context(), "d", doc, 0); err != nil {
			t.Fatalf("Save: %v", err)
		}
		doc[0] = 'X'
		loaded, _, err := s.Load(t.Context(), "d")
		if err != nil || string(loaded) != "keep" {
			t.Fatalf("Load = %q, %v: the store kept the caller's slice", loaded, err)
		}
		loaded[0] = 'X'
		if again, _ := load(t, s, "d"); again != "keep" {
			t.Errorf("Load = %q: the store handed out its own slice", again)
		}
	})

	t.Run("Concurrent", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		save(t, s, "d", "start", 0)
		_, version := load(t, s, "d")
		var wg sync.WaitGroup
		errs := make([]error, 16)
		for i := range errs {
			wg.Go(func() {
				errs[i] = s.Save(context.WithoutCancel(t.Context()), "d", []byte("w"), version)
			})
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ca.ErrConflict):
				t.Errorf("Save = %v, want nil or ErrConflict", err)
			}
		}
		if won != 1 {
			t.Errorf("%d concurrent saves of one version succeeded, want 1", won)
		}
	})
}
