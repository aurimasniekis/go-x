package ca_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// A sealed key only opens in the domain, generation and role it was made for.
func TestMovedKey(t *testing.T) {
	t.Parallel()
	stored := func(t *testing.T, e env, domain string, i int, field string) (v any) {
		t.Helper()
		editDocument(t, e.store, domain, func(doc map[string]any) { v = genDoc(doc, i)[field] })
		return v
	}
	setup := func(t *testing.T) env {
		t.Helper()
		e := newEnv(t)
		create(t, e.m, "a", ca.Spec{})
		create(t, e.m, "b", ca.Spec{})
		announce(t, e.m, "a")
		return e
	}
	for _, tt := range []struct {
		name, from string
		gen        int
		field      string
	}{
		{"another domain", "b", 0, "issuer_key"},
		{"another generation", "a", 1, "issuer_key"},
		{"another role", "a", 0, "root_key"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			key := stored(t, e, tt.from, tt.gen, tt.field)
			editDocument(t, e.store, "a", func(doc map[string]any) { genDoc(doc, 0)["issuer_key"] = key })
			m := e.manager(t)
			_, err := m.Certificate(t.Context(), "a", "a.test")
			wantErr(t, err, ca.ErrSeal)
		})
	}
	// Root keys are opened only when needed, and are bound the same way.
	t.Run("root key", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		key := stored(t, e, "b", 0, "root_key")
		editDocument(t, e.store, "a", func(doc map[string]any) { genDoc(doc, 0)["root_key"] = key })
		m := e.manager(t)
		_, err := m.RenewIssuer(t.Context(), "a")
		wantErr(t, err, ca.ErrSeal)
	})
	t.Run("whole document", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		raw, _, err := e.store.Load(t.Context(), "a")
		must(t, err)
		must(t, e.store.Save(t.Context(), "c", raw, 0))
		_, err = e.m.Certificate(t.Context(), "c", "a.test")
		wantErr(t, err, ca.ErrCorrupt)
	})
}

func TestWrongSealer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{})
	m, err := ca.New(e.store, catest.NewSealer(), ca.WithClock(e.clock.Now))
	must(t, err)
	wantErr(t, m.Reload(t.Context(), "d"), ca.ErrSeal)
	_, _, err = m.Roots(t.Context(), "d")
	wantErr(t, err, ca.ErrSeal)
	e.clock.Advance(time.Hour)
	_, err = m.Create(t.Context(), "d", ca.Spec{})
	wantErr(t, err, ca.ErrSeal)
}

type brokenSealer struct{ catest.Sealer }

func (*brokenSealer) Seal([]byte, []byte) ([]byte, error) { return nil, errSink }

func TestSealFailure(t *testing.T) {
	t.Parallel()
	m, err := ca.New(ca.NewMemory(), &brokenSealer{}, ca.WithClock(newClock().Now))
	must(t, err)
	_, err = m.Create(t.Context(), "d", ca.Spec{})
	wantErr(t, err, ca.ErrSeal)
	_, err = m.Request(t.Context(), "d", ca.Spec{})
	wantErr(t, err, ca.ErrSeal)
	s := newSigner(t)
	_, err = m.Adopt(t.Context(), "d", ca.External{Root: s.Root, Chain: chain(s.Issuer), Key: s.IssuerKey})
	wantErr(t, err, ca.ErrSeal)
}

func TestCorruptDocument(t *testing.T) {
	t.Parallel()
	tests := map[string]func(doc map[string]any){
		"format":        func(d map[string]any) { d["format"] = 2 },
		"unknown field": func(d map[string]any) { d["extra"] = 1 },
		"number":        func(d map[string]any) { genDoc(d, 1)["number"] = 1 },
		"state":         func(d map[string]any) { genDoc(d, 0)["state"] = "odd" },
		"two active":    func(d map[string]any) { genDoc(d, 1)["state"] = "active" },
		"root":          func(d map[string]any) { genDoc(d, 0)["root"] = "AAAA" },
		"chain":         func(d map[string]any) { genDoc(d, 0)["chain"] = []any{"AAAA"} },
		"no issuer":     func(d map[string]any) { genDoc(d, 0)["chain"] = []any{} },
		"cross":         func(d map[string]any) { genDoc(d, 1)["cross"] = "AAAA" },
		"key of another issuer": func(d map[string]any) {
			genDoc(d, 0)["chain"] = genDoc(d, 1)["chain"]
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			create(t, e.m, "d", ca.Spec{})
			announce(t, e.m, "d")
			editDocument(t, e.store, "d", change)
			wantErr(t, e.manager(t).Reload(t.Context(), "d"), ca.ErrCorrupt)
		})
	}
}
