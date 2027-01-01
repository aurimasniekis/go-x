package ca_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// opaque is a key that cannot be exported, as in a KMS.
type opaque struct{ key *ecdsa.PrivateKey }

func (o opaque) Public() crypto.PublicKey { return o.key.Public() }

func (o opaque) Sign(r io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	return o.key.Sign(r, digest, opts)
}

// signRequest plays the owner of an offline root: it signs the request under
// a new root.
func signRequest(tb testing.TB, csrPEM []byte, now time.Time) (root, issuer *x509.Certificate) {
	tb.Helper()
	block, _ := pem.Decode(csrPEM)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		tb.Fatalf("not a certificate request: %q", csrPEM)
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	must(tb, err)
	must(tb, csr.CheckSignature())
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(tb, err)
	tmpl := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "offline root"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	sign := func(t2, parent *x509.Certificate, pub any) *x509.Certificate {
		der, err := x509.CreateCertificate(rand.Reader, t2, parent, pub, key)
		must(tb, err)
		cert, err := x509.ParseCertificate(der)
		must(tb, err)
		return cert
	}
	root = sign(tmpl, tmpl, key.Public())
	issuer = sign(&x509.Certificate{
		Subject: csr.Subject, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}, root, csr.PublicKey)
	return root, issuer
}

func TestAdoptKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := newSigner(t)
	g, err := e.m.Adopt(t.Context(), "d", ca.External{Root: s.Root, Chain: chain(s.Issuer), Key: s.IssuerKey})
	must(t, err)
	if g.State != ca.Active || !g.External || !g.Root.Equal(s.Root) || !g.Issuer.Equal(s.Issuer) {
		t.Fatalf("generation = %+v", g)
	}
	_, err = e.m.RenewIssuer(t.Context(), "d")
	wantErr(t, err, ca.ErrExternal)
	// The exportable key was sealed: another process needs nothing else.
	cert := certificate(t, e.manager(t), "d", "a.test")
	must(t, verify(cert, s.Root, cert.Certificate[1:], "a.test", e.clock.Now()))
	e.clock.Advance(300 * 24 * time.Hour)
	must(t, e.m.Maintain(t.Context()))
	gens, err := e.m.Generations(t.Context(), "d")
	must(t, err)
	if !gens[0].Issuer.Equal(s.Issuer) {
		t.Error("Maintain changed an external issuer")
	}
}

// A new issuer or root of an adopted CA is another generation.
func TestAdoptRotation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	old, next := newSigner(t), newSigner(t)
	adoptSigner(t, e.m, old, old)
	g, err := e.m.Adopt(t.Context(), "d", next.External())
	must(t, err)
	if g.State != ca.Announced || len(g.Chain) != 1 {
		t.Fatalf("generation = %+v", g)
	}
	e.clock.Advance(time.Minute)
	must(t, e.m.Activate(t.Context(), "d", 2))
	cert := certificate(t, e.m, "d", "a.test")
	must(t, verify(cert, next.Root, cert.Certificate[1:], "a.test", e.clock.Now()))
	// Nothing is cross-signed, so no retire check is needed.
	e.clock.Advance(26 * time.Hour)
	must(t, e.m.Retire(t.Context(), "d", 1))
}

// A managed CA can hand over to somebody else's root.
func TestAdoptAfterCreate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{})
	s := newSigner(t)
	g, err := e.m.Adopt(t.Context(), "d", s.External())
	must(t, err)
	if g.State != ca.Announced {
		t.Fatalf("state = %s", g.State)
	}
}

func TestOpaqueKeyAndSigner(t *testing.T) {
	t.Parallel()
	s := newSigner(t)
	for _, k := range []struct {
		name     string
		external ca.External
		key      crypto.Signer
		signer   ca.Signer
	}{
		{"opaque key", ca.External{Root: s.Root, Chain: chain(s.Issuer), Key: opaque{s.IssuerKey}}, opaque{s.IssuerKey}, nil},
		{"signer", s.External(), nil, s},
	} {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, err := e.m.Adopt(t.Context(), "d", k.external)
			must(t, err)
			certificate(t, e.m, "d", "a.test")

			_, err = e.manager(t).Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrNoKey)

			provide := func(key crypto.Signer, signer ca.Signer, err error) ca.Option {
				return ca.WithExternalKeys(func(_ context.Context, domain string, issuer *x509.Certificate) (crypto.Signer, ca.Signer, error) {
					if domain != "d" || !issuer.Equal(s.Issuer) {
						return nil, nil, errSink
					}
					return key, signer, err
				})
			}
			cert := certificate(t, e.manager(t, provide(k.key, k.signer, nil)), "d", "a.test")
			must(t, verify(cert, s.Root, cert.Certificate[1:], "a.test", e.clock.Now()))

			wrong := opaque{newSigner(t).IssuerKey}
			for _, o := range []ca.Option{
				provide(nil, nil, nil),
				provide(wrong, nil, nil),
				provide(wrong, s, nil),
				provide(nil, nil, errSink),
			} {
				_, err := e.manager(t, o).Certificate(t.Context(), "d", "a.test")
				wantErr(t, err, ca.ErrNoKey)
			}
		})
	}
}

type answering func(ctx context.Context, r ca.LeafRequest) ([][]byte, error)

func (f answering) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) { return f(ctx, r) }

type misbehave func(t *testing.T, s *catest.Signer) ca.Signer

// alter returns a signer that signs something else than asked.
func alter(f func(*ca.LeafRequest)) misbehave {
	return func(_ *testing.T, s *catest.Signer) ca.Signer {
		s.Alter = f
		return s
	}
}

// answer returns a signer whose reply is changed by f.
func answer(f func(s *catest.Signer, chain [][]byte) [][]byte) misbehave {
	return func(_ *testing.T, s *catest.Signer) ca.Signer {
		return answering(func(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
			c, err := s.Sign(ctx, r)
			return f(s, c), err
		})
	}
}

func TestRemoteSignerRefused(t *testing.T) {
	t.Parallel()
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	tests := map[string]misbehave{
		"wrong key":                alter(func(r *ca.LeafRequest) { r.PublicKey = otherKey.Public() }),
		"wrong name":               alter(func(r *ca.LeafRequest) { r.DNSNames = []string{"evil.test"} }),
		"extra name":               alter(func(r *ca.LeafRequest) { r.DNSNames = append(r.DNSNames, "evil.test") }),
		"extra address":            alter(func(r *ca.LeafRequest) { r.IPs = []string{"10.0.0.1"} }),
		"extra URI":                alter(func(r *ca.LeafRequest) { r.URIs = []string{"spiffe://x/y"} }),
		"longer lifetime":          alter(func(r *ca.LeafRequest) { r.NotAfter = r.NotAfter.Add(time.Hour) }),
		"earlier start":            alter(func(r *ca.LeafRequest) { r.NotBefore = r.NotBefore.Add(-time.Hour) }),
		"not yet valid":            alter(func(r *ca.LeafRequest) { r.NotBefore = r.NotBefore.Add(time.Hour) }),
		"client instead of server": alter(func(r *ca.LeafRequest) { r.Client = true }),
		"wrong issuer": func(t *testing.T, _ *catest.Signer) ca.Signer {
			t.Helper()
			return newSigner(t)
		},
		"no certificate":    answer(func(*catest.Signer, [][]byte) [][]byte { return nil }),
		"not a certificate": answer(func(*catest.Signer, [][]byte) [][]byte { return [][]byte{[]byte("x")} }),
		"root in the chain": answer(func(s *catest.Signer, c [][]byte) [][]byte { return append(c, s.Root.Raw) }),
		"error": func(_ *testing.T, s *catest.Signer) ca.Signer {
			s.Err = errors.New("limit exceeded")
			return s
		},
	}
	for name, signer := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := newSigner(t)
			adoptSigner(t, e.m, s, signer(t, s))
			_, err := e.m.Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrSigner)
		})
	}
	// A leaf alone is a complete answer: the stored chain is sent.
	t.Run("leaf only", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := newSigner(t)
		adoptSigner(t, e.m, s, answer(func(_ *catest.Signer, c [][]byte) [][]byte { return c[:1] })(t, s))
		if n := len(certificate(t, e.m, "d", "a.test").Certificate); n != 2 {
			t.Errorf("chain = %d", n)
		}
	})
}

func TestAdoptRefused(t *testing.T) {
	t.Parallel()
	s, other := newSigner(t), newSigner(t)
	tests := map[string]ca.External{
		"neither key nor signer": {Root: s.Root, Chain: chain(s.Issuer)},
		"both":                   {Root: s.Root, Chain: chain(s.Issuer), Key: s.IssuerKey, Signer: s},
		"no root":                {Chain: chain(s.Issuer), Signer: s},
		"no issuer":              {Root: s.Root, Signer: s},
		"missing issuer":         {Root: s.Root, Chain: chain(nil), Signer: s},
		"root as issuer":         {Root: s.Root, Chain: chain(s.Root), Signer: s},
		"issuer as root":         {Root: s.Issuer, Chain: chain(s.Issuer), Signer: s},
		"issuer of another root": {Root: s.Root, Chain: chain(other.Issuer), Signer: s},
		"chain out of order":     {Root: s.Root, Chain: chain(s.Issuer, other.Issuer), Signer: s},
		"key of another":         {Root: s.Root, Chain: chain(s.Issuer), Key: other.IssuerKey},
	}
	for name, ext := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, err := e.m.Adopt(t.Context(), "d", ext)
			wantErr(t, err, ca.ErrInvalidCA)
		})
	}
	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.clock.Advance(2 * 365 * 24 * time.Hour)
		_, err := e.m.Adopt(t.Context(), "d", s.External())
		wantErr(t, err, ca.ErrInvalidCA)
	})
	t.Run("announced already", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{})
		announce(t, e.m, "d")
		_, err := e.m.Adopt(t.Context(), "d", s.External())
		wantErr(t, err, ca.ErrState)
	})
}

func TestRequestInstall(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	stale, err := e.m.Request(ctx, "d", ca.Spec{})
	must(t, err)
	csr, err := e.m.Request(ctx, "d", ca.Spec{Name: "Service"})
	must(t, err)
	_, err = e.m.Certificate(ctx, "d", "a.test")
	wantErr(t, err, ca.ErrNoActive)

	root, issuer := signRequest(t, stale, start)
	_, err = e.m.Install(ctx, "d", root, chain(issuer))
	wantErr(t, err, ca.ErrInvalidCA) // replaced by the second request

	root, issuer = signRequest(t, csr, start)
	if issuer.Subject.CommonName != "Service issuer" {
		t.Errorf("subject = %s", issuer.Subject)
	}
	_, err = e.m.Install(ctx, "d", root, nil)
	wantErr(t, err, ca.ErrInvalidCA)
	// Another process installs it: the key is in the store.
	g, err := e.manager(t).Install(ctx, "d", root, chain(issuer))
	must(t, err)
	if g.State != ca.Active || !g.External {
		t.Fatalf("generation = %+v", g)
	}
	must(t, e.m.Reload(ctx, "d"))
	cert := certificate(t, e.m, "d", "a.test")
	must(t, verify(cert, root, cert.Certificate[1:], "a.test", e.clock.Now()))
	_, err = e.m.Install(ctx, "d", root, chain(issuer))
	wantErr(t, err, ca.ErrNoRequest)

	// Renewal of such an issuer is another request.
	csr, err = e.m.Request(ctx, "d", ca.Spec{})
	must(t, err)
	root2, issuer2 := signRequest(t, csr, start)
	g, err = e.m.Install(ctx, "d", root2, chain(issuer2))
	must(t, err)
	if g.State != ca.Announced || g.Number != 2 {
		t.Errorf("generation = %+v", g)
	}
	csr, err = e.m.Request(ctx, "d", ca.Spec{})
	must(t, err)
	root3, issuer3 := signRequest(t, csr, start)
	_, err = e.m.Install(ctx, "d", root3, chain(issuer3))
	wantErr(t, err, ca.ErrState)

	_, err = e.m.Install(ctx, "nope", root, chain(issuer))
	wantErr(t, err, ca.ErrUnknownDomain)
	_, err = e.m.Request(ctx, "d", ca.Spec{PermittedDNS: []string{"a.test"}})
	wantErr(t, err, ca.ErrInvalidRequest)
	_, err = e.m.Request(ctx, "", ca.Spec{})
	wantErr(t, err, ca.ErrInvalidDomain)
	_, err = e.m.Adopt(ctx, "", ca.External{})
	wantErr(t, err, ca.ErrInvalidDomain)
}
