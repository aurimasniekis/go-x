package ca_test

import (
	"crypto/x509"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
)

func TestAnnounceKeepsConstraints(t *testing.T) {
	t.Parallel()
	spec := ca.Spec{
		Name: "Internal", RootLifetime: 1000 * time.Hour, IssuerLifetime: 100 * time.Hour,
		PermittedDNS: []string{"internal.test"}, ExcludedDNS: []string{"secret.internal.test"},
	}
	setup := func(t *testing.T, opts ...ca.Option) env {
		t.Helper()
		e := newEnv(t, opts...)
		create(t, e.m, "d", spec)
		return e
	}
	t.Run("zero spec", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		g := announce(t, e.m, "d")
		if !slices.Equal(g.Root.PermittedDNSDomains, spec.PermittedDNS) || !slices.Equal(g.Root.ExcludedDNSDomains, spec.ExcludedDNS) ||
			g.Root.Subject.CommonName != "Internal" || g.Root.NotAfter.Sub(e.clock.Now()) != spec.RootLifetime ||
			g.Issuer.NotAfter.Sub(e.clock.Now()) != spec.IssuerLifetime {
			t.Errorf("not as the active generation: %v %v %q", g.Root.PermittedDNSDomains, g.Root.ExcludedDNSDomains, g.Root.Subject)
		}
		e.clock.Advance(time.Minute)
		must(t, e.m.Activate(t.Context(), "d", 2))
		_, err := e.m.Certificate(t.Context(), "d", "bank.example")
		wantErr(t, err, ca.ErrNotPermitted)
	})
	t.Run("wider is refused unless asked for", func(t *testing.T) {
		t.Parallel()
		events := &sink{}
		e := setup(t, ca.WithRecorder(audit.New(events)))
		for _, s := range []ca.Spec{
			{Name: "Internal"},
			{PermittedDNS: []string{"example.com"}},
			{PermittedDNS: []string{"internal.test"}},
		} {
			_, err := e.m.Announce(t.Context(), "d", s)
			wantErr(t, err, ca.ErrWiderConstraints)
		}
		// Following the message does not drop every constraint: a Spec that
		// states nothing else is still the active generation.
		for _, s := range []ca.Spec{{Name: "Internal", AllowWider: true}, {Name: "Internal"}} {
			_, err := e.m.Announce(t.Context(), "d", s)
			wantErr(t, err, ca.ErrWiderConstraints)
			if err == nil || !strings.Contains(err.Error(), "Spec.Unconstrained") {
				t.Errorf("error = %v", err)
			}
		}
		_, err := e.m.Announce(t.Context(), "d", ca.Spec{PermittedDNS: []string{"example.com"}})
		if err == nil || !strings.Contains(err.Error(), "Spec.AllowWider") {
			t.Errorf("error = %v", err)
		}
		_, err = e.m.Announce(t.Context(), "d", ca.Spec{Unconstrained: true, PermittedDNS: []string{"a.test"}})
		wantErr(t, err, ca.ErrInvalidRequest)
		g, err := e.m.Announce(t.Context(), "d", ca.Spec{AllowWider: true})
		must(t, err)
		if !slices.Equal(g.Root.PermittedDNSDomains, spec.PermittedDNS) || !slices.Equal(g.Root.ExcludedDNSDomains, spec.ExcludedDNS) ||
			g.Root.Subject.CommonName != "Internal" {
			t.Errorf("AllowWider alone changed the CA: %v %q", g.Root.PermittedDNSDomains, g.Root.Subject)
		}
		g, err = setup(t, ca.WithRecorder(audit.New(events))).m.Announce(t.Context(), "d", ca.Spec{Unconstrained: true})
		must(t, err)
		if len(g.Root.PermittedDNSDomains)+len(g.Root.ExcludedDNSDomains) != 0 || g.Root.Subject.CommonName != "Internal" {
			t.Errorf("constraints = %v", g.Root.PermittedDNSDomains)
		}
		events.mu.Lock()
		defer events.mu.Unlock()
		if last := events.events[len(events.events)-1]; last.Details["widened"] != true {
			t.Errorf("audit details = %v", last.Details)
		}
	})
	t.Run("narrower is allowed", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		_, err := e.m.Announce(t.Context(), "d", ca.Spec{
			PermittedDNS: []string{"api.internal.test"},
		})
		must(t, err)
	})
	t.Run("without an active generation the last one counts", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		rotate(t, e, "d")
		must(t, e.m.Revoke(t.Context(), "d", 2, ""))
		_, err := e.m.Announce(t.Context(), "d", ca.Spec{Name: "x"})
		wantErr(t, err, ca.ErrWiderConstraints)
		g := announce(t, e.m, "d")
		if !slices.Equal(g.Root.PermittedDNSDomains, spec.PermittedDNS) {
			t.Errorf("constraints = %v", g.Root.PermittedDNSDomains)
		}
	})
	t.Run("after an external CA its certificates count", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		root := makeCA(t, "root", 2, nil, nil)
		issuer := constrained(t, root, []string{"corp.test"}, []string{"hr.corp.test"})
		_, err := e.m.Adopt(t.Context(), "d", ca.External{Root: root.cert, Chain: chain(issuer.cert), Key: issuer.key})
		must(t, err)
		_, err = e.m.Announce(t.Context(), "d", ca.Spec{Name: "x"})
		wantErr(t, err, ca.ErrWiderConstraints)
		g := announce(t, e.m, "d")
		if !slices.Equal(g.Root.PermittedDNSDomains, []string{"corp.test"}) ||
			!slices.Equal(g.Root.ExcludedDNSDomains, []string{"hr.corp.test"}) {
			t.Errorf("constraints = %v %v", g.Root.PermittedDNSDomains, g.Root.ExcludedDNSDomains)
		}
	})
}

// A managed CA limits neither names nor usage, so following an issuer that does
// is wider.
func TestAnnounceAfterLimitedIssuer(t *testing.T) {
	t.Parallel()
	root := makeCA(t, "root", 2, nil, nil)
	for name, tt := range map[string]struct {
		limit         func(*x509.Certificate)
		unconstrained bool // AllowWider alone is not enough
	}{
		"server only": {limit: func(c *x509.Certificate) {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}},
		"mail constraint": {unconstrained: true, limit: func(c *x509.Certificate) {
			c.PermittedEmailAddresses = []string{"corp.test"}
		}},
		"excluded everything": {limit: func(c *x509.Certificate) {
			c.ExcludedDNSDomains = []string{""}
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}, unconstrained: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			issuer := customCA(t, root, tt.limit)
			_, err := e.m.Adopt(t.Context(), "d", ca.External{Root: root.cert, Chain: chain(issuer.cert), Key: issuer.key})
			must(t, err)
			_, err = e.m.Announce(t.Context(), "d", ca.Spec{})
			wantErr(t, err, ca.ErrWiderConstraints)
			s := ca.Spec{AllowWider: true}
			if tt.unconstrained {
				s = ca.Spec{Unconstrained: true}
			}
			_, err = e.m.Announce(t.Context(), "d", s)
			must(t, err)
		})
	}
}
