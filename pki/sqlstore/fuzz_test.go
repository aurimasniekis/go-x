package sqlstore_test

import (
	"bytes"
	"slices"
	"testing"
)

// FuzzStore checks that any name and document come back as they were saved.
func FuzzStore(f *testing.F) {
	f.Add("tenant", []byte("doc"))
	f.Add("a\x00b", []byte{})
	f.Add("\xff", []byte{0, 1, 2})
	f.Add("", []byte("x"))
	f.Fuzz(func(t *testing.T, domain string, doc []byte) {
		ctx := t.Context()
		s := newStore(t, openDB(t))
		must(t, s.Save(ctx, domain, doc, 0))
		got, version, err := s.Load(ctx, domain)
		must(t, err)
		if version != 1 || !bytes.Equal(got, doc) {
			t.Fatalf("Load(%q) = %q, %d, want %q", domain, got, version, doc)
		}
		domains, err := s.Domains(ctx)
		must(t, err)
		if !slices.Equal(domains, []string{domain}) {
			t.Fatalf("Domains = %q, want %q", domains, domain)
		}
	})
}
