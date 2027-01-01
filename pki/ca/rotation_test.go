package ca_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
)

// The table of the rotation guide: which clients accept a server of the new
// generation, with and without the cross certificate.
func TestRotationTrustTable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	first := create(t, e.m, "d", ca.Spec{})
	if first.Root.MaxPathLen != 2 {
		t.Fatalf("root path length = %d, want 2", first.Root.MaxPathLen)
	}
	second := rotate(t, e, "d")
	unrelated := create(t, e.m, "other", ca.Spec{})

	cert := certificate(t, e.m, "d", "api.example.test")
	if len(cert.Certificate) != 3 {
		t.Fatalf("chain has %d certificates, want leaf, issuer and cross certificate", len(cert.Certificate))
	}
	with, without := cert.Certificate[1:], cert.Certificate[1:2]

	tests := []struct {
		name   string
		root   *x509.Certificate
		send   [][]byte
		accept bool
	}{
		{"old root, with cross certificate", first.Root, with, true},
		{"old root, without", first.Root, without, false},
		{"new root, with cross certificate", second.Root, with, true},
		{"new root, without", second.Root, without, true},
		{"unrelated root, with cross certificate", unrelated.Root, with, false},
		{"unrelated root, without", unrelated.Root, without, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := verify(cert, tt.root, tt.send, "api.example.test", e.clock.Now())
			if (err == nil) != tt.accept {
				t.Errorf("verify = %v, want accepted %v", err, tt.accept)
			}
		})
	}
}

// A second rotation keeps working for clients of the generation before.
func TestSecondRotation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, ca.WithRetireCheck(confirm))
	create(t, e.m, "d", ca.Spec{})
	second := rotate(t, e, "d")
	e.clock.Advance(26 * time.Hour)
	must(t, e.m.Retire(t.Context(), "d", 1))
	third := rotate(t, e, "d")
	cert := certificate(t, e.m, "d", "a.test")
	for _, root := range []*x509.Certificate{second.Root, third.Root} {
		must(t, verify(cert, root, cert.Certificate[1:], "a.test", e.clock.Now()))
	}
}

// There is no cross certificate without an old root that can sign one.
func TestNoCrossCertificate(t *testing.T) {
	t.Parallel()
	t.Run("expired root", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{RootLifetime: time.Hour})
		e.clock.Advance(2 * time.Hour)
		if g := announce(t, e.m, "d"); len(g.Chain) != 1 {
			t.Errorf("chain = %d", len(g.Chain))
		}
	})
	t.Run("adopted predecessor", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := newSigner(t)
		adoptSigner(t, e.m, s, s)
		if g := announce(t, e.m, "d"); len(g.Chain) != 1 {
			t.Errorf("chain = %d", len(g.Chain))
		}
	})
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// constrained makes an issuer with name constraints below root.
func constrained(t *testing.T, root testCA, permitted, excluded []string) testCA {
	t.Helper()
	return customCA(t, root, func(c *x509.Certificate) {
		c.PermittedDNSDomains, c.ExcludedDNSDomains = permitted, excluded
	})
}

// customCA makes an issuer below root, changed by edit.
func customCA(t *testing.T, root testCA, edit func(*x509.Certificate)) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	tmpl := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "custom issuer"},
		NotBefore: start.Add(-time.Hour), NotAfter: start.Add(24 * 365 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}
	edit(tmpl)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, root.cert, key.Public(), root.key)
	must(t, err)
	cert, err := x509.ParseCertificate(der)
	must(t, err)
	return testCA{cert, key}
}

func makeCA(t *testing.T, name string, pathLen int, parent *testCA, key *ecdsa.PrivateKey) testCA {
	t.Helper()
	if key == nil {
		var err error
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(t, err)
	}
	tmpl := &x509.Certificate{
		Subject:   pkix.Name{CommonName: name},
		NotBefore: start.Add(-time.Hour), NotAfter: start.Add(24 * 365 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
		MaxPathLen: pathLen, MaxPathLenZero: pathLen == 0,
	}
	signer, signerCert := crypto.Signer(key), tmpl
	if parent != nil {
		signer, signerCert = parent.key, parent.cert
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, key.Public(), signer)
	must(t, err)
	cert, err := x509.ParseCertificate(der)
	must(t, err)
	return testCA{cert, key}
}

// With a path length of 1 the old root cannot carry a cross certificate, which
// is why Adopt refuses such a root.
func TestPathLengthOne(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		pathLen int
		accept  bool
	}{{"one", 1, false}, {"two", 2, true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			old := makeCA(t, "old root", tt.pathLen, nil, nil)
			next := makeCA(t, "new root", 2, nil, nil)
			cross := makeCA(t, "new root", 1, &old, next.key)
			issuer := makeCA(t, "issuer", 0, &next, nil)
			leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			must(t, err)
			der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
				NotBefore: start.Add(-time.Minute), NotAfter: start.Add(time.Hour), DNSNames: []string{"a.test"},
			}, issuer.cert, leafKey.Public(), issuer.key)
			must(t, err)
			leaf, err := x509.ParseCertificate(der)
			must(t, err)

			roots, inter := x509.NewCertPool(), x509.NewCertPool()
			roots.AddCert(old.cert)
			inter.AddCert(issuer.cert)
			inter.AddCert(cross.cert)
			_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: start})
			if (err == nil) != tt.accept {
				t.Errorf("verify through the cross certificate = %v, want accepted %v", err, tt.accept)
			}

			// The same root, offered for adoption with an issuer below it.
			adopted := makeCA(t, "external issuer", 0, &old, nil)
			e := newEnv(t)
			_, err = e.m.Adopt(t.Context(), "d", ca.External{
				Root: old.cert, Chain: chain(adopted.cert), Key: adopted.key,
			})
			if tt.accept {
				must(t, err)
			} else {
				wantErr(t, err, ca.ErrInvalidCA)
			}
		})
	}
}
