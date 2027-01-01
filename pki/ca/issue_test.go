package ca_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// gate holds every Sign until it is opened.
type gate struct {
	*catest.Signer

	open chan struct{}
}

func (g gate) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
	select {
	case <-g.open:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Signer.Sign(ctx, r)
}

func TestParallelRequestsIssueOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		s := newSigner(t)
		g := gate{s, make(chan struct{})}
		adoptSigner(t, e.m, s, g)

		// The first caller, which starts the issue, is the one that gives up.
		canceled, cancel := context.WithCancel(t.Context())
		var canceledErr error
		var first, rest sync.WaitGroup
		first.Go(func() { _, canceledErr = e.m.Certificate(canceled, "d", "a.test") })
		synctest.Wait()
		serials := make([]string, 100)
		errs := make([]error, 100)
		for i := range serials {
			rest.Go(func() {
				cert, err := e.m.Certificate(t.Context(), "d", "A.test.")
				errs[i] = err
				if err == nil {
					serials[i] = cert.Leaf.SerialNumber.String()
				}
			})
		}
		synctest.Wait()
		cancel()
		first.Wait()
		wantErr(t, canceledErr, context.Canceled)
		close(g.open)
		rest.Wait()

		for i := range serials {
			must(t, errs[i])
			if serials[i] != serials[0] {
				t.Fatalf("caller %d got another certificate", i)
			}
		}
		if s.Calls() != 1 {
			t.Errorf("signed %d times, want once", s.Calls())
		}
	})
}

func TestIssueTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueTimeout(time.Second))
		s := newSigner(t)
		adoptSigner(t, e.m, s, gate{s, make(chan struct{})})
		_, err := e.m.Certificate(t.Context(), "d", "a.test")
		wantErr(t, err, context.DeadlineExceeded)
		wantErr(t, err, ca.ErrSigner)
	})
}

// A leaf signed while its generation was revoked is not handed out.
func TestRevokeDuringIssue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		s := newSigner(t)
		g := gate{s, make(chan struct{})}
		adoptSigner(t, e.m, s, g)
		var err, direct error
		var wg sync.WaitGroup
		wg.Go(func() { _, err = e.m.Certificate(t.Context(), "d", "a.test") })
		wg.Go(func() {
			_, direct = e.m.Issue(t.Context(), ca.LeafRequest{Domain: "d", DNSNames: []string{"b.test"}})
		})
		synctest.Wait()
		must(t, e.m.Revoke(t.Context(), "d", 1, ""))
		close(g.open)
		wg.Wait()
		wantErr(t, err, ca.ErrNoActive)
		wantErr(t, direct, ca.ErrConflict)
	})
}

func TestCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t, ca.WithCacheSize(2))
	s := newSigner(t)
	adoptSigner(t, e.m, s, s)
	steps := []struct {
		host  string
		calls int
	}{
		{"a.test", 1},
		{"b.test", 2},
		{"a.test", 2},
		{"c.test", 3}, // drops b, the least recently used
		{"a.test", 3},
		{"c.test", 3},
		{"b.test", 4},
		{"a.test", 5},
	}
	for i, step := range steps {
		certificate(t, e.m, "d", step.host)
		if s.Calls() != step.calls {
			t.Fatalf("step %d (%s): %d signatures, want %d", i, step.host, s.Calls(), step.calls)
		}
	}
	// The caller's copy is its own.
	c := certificate(t, e.m, "d", "a.test")
	c.Certificate[0] = nil
	if certificate(t, e.m, "d", "a.test").Certificate[0] == nil {
		t.Error("the cached chain was changed through the returned value")
	}
}

func TestRenewal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		s := newSigner(t)
		adoptSigner(t, e.m, s, s)
		get := func() string {
			t.Helper()
			cert := certificate(t, e.m, "d", "a.test")
			synctest.Wait() // let a renewal beside it finish
			return cert.Leaf.SerialNumber.String()
		}
		first := certificate(t, e.m, "d", "a.test")
		if got := first.Leaf.NotAfter.Sub(first.Leaf.NotBefore); got != 24*time.Hour+5*time.Minute {
			t.Errorf("validity = %s", got)
		}
		serial := first.Leaf.SerialNumber.String()
		e.clock.Advance(11 * time.Hour)
		if get() != serial || s.Calls() != 1 {
			t.Fatalf("renewed before half life")
		}
		e.clock.Advance(2 * time.Hour)
		if got := get(); got != serial {
			t.Errorf("the caller waited for the renewal")
		}
		second := get()
		if second == serial || s.Calls() != 2 {
			t.Fatalf("not renewed after half life, %d calls", s.Calls())
		}
		// A failed renewal serves the leaf while it is valid, is not retried
		// on every call, and the error shows once nothing valid is left.
		s.Err = errSink
		e.clock.Advance(13 * time.Hour)
		for range 5 {
			if get() != second {
				t.Fatalf("expected the cached leaf")
			}
		}
		if s.Calls() != 3 {
			t.Errorf("%d calls, want one failed renewal", s.Calls())
		}
		e.clock.Advance(31 * time.Second)
		get()
		if s.Calls() != 4 {
			t.Errorf("%d calls, want a retry after the pause", s.Calls())
		}
		e.clock.Advance(12 * time.Hour)
		_, err := e.m.Certificate(t.Context(), "d", "a.test")
		wantErr(t, err, ca.ErrSigner)
		wantErr(t, err, errSink)
	})
}

func TestNoLeafOutlivesItsIssuer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		spec ca.Spec
	}{
		{"short issuer", ca.Spec{IssuerLifetime: 2 * time.Hour}},
		{"short root", ca.Spec{RootLifetime: 2 * time.Hour}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			g := create(t, e.m, "d", tt.spec)
			cert := certificate(t, e.m, "d", "a.test")
			end := start.Add(2 * time.Hour)
			if !cert.Leaf.NotAfter.Equal(end) || !g.Issuer.NotAfter.Equal(end) {
				t.Errorf("leaf ends %s, issuer %s", cert.Leaf.NotAfter, g.Issuer.NotAfter)
			}
			asked, err := e.m.Issue(t.Context(), ca.LeafRequest{Domain: "d", DNSNames: []string{"a.test"}, NotAfter: end.Add(time.Hour)})
			must(t, err)
			if asked.Leaf.NotAfter.After(end) {
				t.Errorf("Issue leaf ends %s", asked.Leaf.NotAfter)
			}
			e.clock.Advance(3 * time.Hour)
			_, err = e.m.Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrExpired)
		})
	}
}

func TestHosts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	g := create(t, e.m, "default", ca.Spec{})
	for _, host := range []string{"a.test", "Sub.Example.TEST.", "localhost", "under_score.test", "10.1.2.3", "2001:db8::1", "::ffff:10.0.0.1"} {
		// The tenant "" is the domain "default".
		cert := certificate(t, e.m, "", host)
		name := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "::ffff:"), "."))
		must(t, verify(cert, g.Root, cert.Certificate[1:], name, e.clock.Now()))
		if len(cert.Leaf.DNSNames)+len(cert.Leaf.IPAddresses) != 1 {
			t.Errorf("%s: %d names", host, len(cert.Leaf.DNSNames)+len(cert.Leaf.IPAddresses))
		}
	}
	kelvin := string(rune(0x212A)) + ".test" // lower-cases to an ASCII letter
	for _, host := range []string{"", ".", "a..test", "*.test", "a.test:443", "0x7f000001", "a.0x1", "a.0X", "-a.test", "a b", "1.2.3", "fe80::1%eth0", kelvin, "a.test/x", strings.Repeat("a", 64) + ".test"} {
		_, err := e.m.Certificate(t.Context(), "", host)
		wantErr(t, err, ca.ErrInvalidRequest)
	}
}

func TestDomains(t *testing.T) {
	t.Parallel()
	e := newEnv(t, ca.WithDomain(func(tenant string) string { return "ca-" + tenant }))
	a := create(t, e.m, "ca-a", ca.Spec{})
	b := create(t, e.m, "ca-b", ca.Spec{})
	first, second := certificate(t, e.m, "a", "x.test"), certificate(t, e.m, "b", "x.test")
	must(t, verify(first, a.Root, first.Certificate[1:], "x.test", e.clock.Now()))
	must(t, verify(second, b.Root, second.Certificate[1:], "x.test", e.clock.Now()))
	if verify(second, a.Root, second.Certificate[1:], "x.test", e.clock.Now()) == nil {
		t.Error("domains share a root")
	}
	// An unknown domain is an error, never a new CA.
	_, err := e.m.Certificate(t.Context(), "c", "x.test")
	wantErr(t, err, ca.ErrUnknownDomain)
	domains, err := e.store.Domains(t.Context())
	must(t, err)
	if !slices.Equal(domains, []string{"ca-a", "ca-b"}) {
		t.Errorf("domains = %q", domains)
	}
	for _, bad := range []string{"", "a\x00", "\xff", strings.Repeat("d", 101)} {
		_, _, err := e.m.Roots(t.Context(), bad)
		wantErr(t, err, ca.ErrInvalidDomain)
		wantErr(t, e.m.Reload(t.Context(), bad), ca.ErrInvalidDomain)
		_, err = e.m.Create(t.Context(), bad, ca.Spec{})
		wantErr(t, err, ca.ErrInvalidDomain)
	}
	_, err = e.m.Create(t.Context(), "ca-a", ca.Spec{})
	wantErr(t, err, ca.ErrExists)
}

func TestNameConstraints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	g := create(t, e.m, "d", ca.Spec{PermittedDNS: []string{"internal.test"}, ExcludedDNS: []string{"secret.internal.test"}})
	if !g.Root.PermittedDNSDomainsCritical || !g.Issuer.PermittedDNSDomainsCritical {
		t.Error("name constraints are not critical")
	}
	certificate(t, e.m, "d", "api.internal.test")
	// DNS constraints say nothing about addresses.
	certificate(t, e.m, "d", "192.0.2.1")
	for _, host := range []string{"example.com", "x.secret.internal.test"} {
		_, err := e.m.Certificate(t.Context(), "d", host)
		wantErr(t, err, ca.ErrNotPermitted)
	}
	for _, s := range []ca.Spec{
		{PermittedDNS: []string{"bad name"}},
		{RootLifetime: -time.Hour},
		{IssuerLifetime: time.Minute},
	} {
		_, err := e.m.Create(t.Context(), "e", s)
		wantErr(t, err, ca.ErrInvalidRequest)
		_, err = e.m.Announce(t.Context(), "d", s)
		wantErr(t, err, ca.ErrInvalidRequest)
	}
}

func TestIssue(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	g := create(t, e.m, "d", ca.Spec{})
	ctx := t.Context()

	cert, err := e.m.Issue(ctx, ca.LeafRequest{
		Domain: "d", Client: true, DNSNames: []string{"svc.test", "*.svc.test"}, IPs: []string{"10.0.0.1"},
		URIs: []string{"spiffe://example.test/svc"}, NotBefore: start, NotAfter: start.Add(time.Hour),
	})
	must(t, err)
	leaf := cert.Leaf
	if !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}) ||
		len(leaf.DNSNames) != 2 || len(leaf.URIs) != 1 || !leaf.NotBefore.Equal(start) || !leaf.NotAfter.Equal(start.Add(time.Hour)) {
		t.Errorf("leaf = %v %v %v %s %s", leaf.ExtKeyUsage, leaf.DNSNames, leaf.URIs, leaf.NotBefore, leaf.NotAfter)
	}
	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() || !key.PublicKey.Equal(leaf.PublicKey) {
		t.Errorf("private key does not belong to the leaf")
	}

	own, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	must(t, err)
	cert, err = e.m.Issue(ctx, ca.LeafRequest{Domain: "d", IPs: []string{"::1"}, PublicKey: own.Public(), NotBefore: start.Add(-time.Hour)})
	must(t, err)
	var public crypto.PublicKey = cert.Leaf.PublicKey
	if cert.PrivateKey != nil || !own.PublicKey.Equal(public) {
		t.Errorf("the caller's key was not used")
	}
	if !cert.Leaf.NotBefore.Equal(start.Add(-5 * time.Minute)) {
		t.Errorf("NotBefore = %s, want at most five minutes back", cert.Leaf.NotBefore)
	}
	must(t, verify(cert, g.Root, cert.Certificate[1:], "::1", e.clock.Now()))

	long := make([]string, 101)
	for i := range long {
		long[i] = "a.test"
	}
	for name, r := range map[string]ca.LeafRequest{
		"no names":       {},
		"too many":       {DNSNames: long},
		"bad name":       {DNSNames: []string{"a..b"}},
		"bare wildcard":  {DNSNames: []string{"*"}},
		"bad address":    {IPs: []string{"300.0.0.1"}},
		"bad URI":        {URIs: []string{"no scheme"}},
		"empty validity": {DNSNames: []string{"a.test"}, NotAfter: start.Add(-time.Minute)},
		"later start":    {DNSNames: []string{"a.test"}, NotBefore: start.Add(48 * time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r.Domain = "d"
			_, err := e.m.Issue(t.Context(), r)
			wantErr(t, err, ca.ErrInvalidRequest)
		})
	}
	_, err = e.m.Issue(ctx, ca.LeafRequest{Domain: "nope", DNSNames: []string{"a.test"}})
	wantErr(t, err, ca.ErrUnknownDomain)
}

func TestIssueAudit(t *testing.T) {
	t.Parallel()
	for name, strict := range map[string]bool{"counted": false, "strict": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			events := &sink{}
			opts := []ca.Option{ca.WithRecorder(audit.New(events))}
			if strict {
				opts = append(opts, ca.WithStrictAudit())
			}
			e := newEnv(t, opts...)
			create(t, e.m, "d", ca.Spec{})
			cert := certificate(t, e.m, "d", "a.test")

			events.mu.Lock()
			ev := events.events[len(events.events)-1]
			events.mu.Unlock()
			if ev.Action != "ca.certificate.issue" || ev.Target.ID != "d" ||
				ev.Details["serial"] != cert.Leaf.SerialNumber.Text(16) || ev.Details["generation"] == nil ||
				ev.Details["expires_at"] == nil || ev.Details["hosts"] == nil {
				t.Errorf("event = %+v", ev)
			}

			events.set("ca.certificate.issue", true)
			_, err := e.m.Certificate(t.Context(), "d", "b.test")
			if !strict {
				must(t, err)
				if e.m.LostAuditEvents() != 1 {
					t.Errorf("lost = %d", e.m.LostAuditEvents())
				}
				return
			}
			wantErr(t, err, errSink)
			events.set("ca.certificate.issue", false)
			// The unrecorded leaf was not cached.
			n := len(events.actions())
			certificate(t, e.m, "d", "b.test")
			if len(events.actions()) != n+1 {
				t.Error("no new issue after the refused one")
			}
		})
	}
}
