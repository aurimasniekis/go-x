package ca_test

import (
	"crypto/x509"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/pki/ca"
)

// FuzzDocument feeds the loader what a damaged store could hold.
func FuzzDocument(f *testing.F) {
	e := newEnv(f)
	create(f, e.m, "d", ca.Spec{})
	announce(f, e.m, "d")
	raw, _, err := e.store.Load(f.Context(), "d")
	must(f, err)
	f.Add(raw)
	f.Add([]byte(`{"format":1,"domain":"d","generations":[{}]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, doc []byte) {
		store := ca.NewMemory()
		must(t, store.Save(t.Context(), "d", doc, 0))
		m, err := ca.New(store, e.sealer, ca.WithClock(e.clock.Now))
		must(t, err)
		if err := m.Reload(t.Context(), "d"); err != nil {
			if !errors.Is(err, ca.ErrCorrupt) && !errors.Is(err, ca.ErrSeal) {
				t.Fatalf("Reload = %v", err)
			}
			return
		}
		_, _, _ = m.Roots(t.Context(), "d")
		_, _ = m.Generations(t.Context(), "d")
		_, _ = m.Certificate(t.Context(), "d", "a.test")
	})
}

// FuzzHost checks that whatever is accepted as a host is certified as exactly
// one name.
func FuzzHost(f *testing.F) {
	e := newEnv(f)
	g := create(f, e.m, "d", ca.Spec{})
	for _, s := range []string{"a.test", "A.Test.", "10.0.0.1", "::1", "*.a", "a:1", string(rune(0x212A))} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, host string) {
		cert, err := e.m.Certificate(t.Context(), "d", host)
		if err != nil {
			if !errors.Is(err, ca.ErrInvalidRequest) {
				t.Fatalf("Certificate(%q) = %v", host, err)
			}
			return
		}
		leaf := cert.Leaf
		if len(leaf.DNSNames)+len(leaf.IPAddresses) != 1 {
			t.Fatalf("%q: names %v %v", host, leaf.DNSNames, leaf.IPAddresses)
		}
		roots, inter := x509.NewCertPool(), x509.NewCertPool()
		roots.AddCert(g.Root)
		inter.AddCert(g.Issuer)
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: e.clock.Now()}); err != nil {
			t.Fatalf("%q: %v", host, err)
		}
	})
}
