package ca

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	backdate             = 5 * time.Minute
	defaultIssuerLife    = 30 * 24 * time.Hour
	defaultRootYears     = 2
	managedRootPathLen   = 2 // a cross certificate and an issuer below the old root
	minExternalRootDepth = 2
)

// clock returns the current time as certificates hold it: UTC, whole seconds.
func (m *Manager) clock() time.Time { return m.now().UTC().Truncate(time.Second) }

func newKey() (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("ca: generate key: %w", err)
	}
	return key, nil
}

func samePublicKey(a, b crypto.PublicKey) bool {
	k, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && k.Equal(b)
}

func validAt(c *x509.Certificate, t time.Time) bool {
	return !t.Before(c.NotBefore) && !t.After(c.NotAfter)
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func issuerLifetime(s Spec) time.Duration {
	if s.IssuerLifetime == 0 {
		return defaultIssuerLife
	}
	return s.IssuerLifetime
}

func checkSpec(s Spec) error {
	if s.RootLifetime < 0 || s.IssuerLifetime < 0 ||
		(s.RootLifetime != 0 && s.RootLifetime < time.Hour) ||
		(s.IssuerLifetime != 0 && s.IssuerLifetime < time.Hour) {
		return fmt.Errorf("%w: lifetimes are zero or at least an hour", ErrInvalidRequest)
	}
	if s.Unconstrained && len(s.PermittedDNS)+len(s.ExcludedDNS) > 0 {
		return fmt.Errorf("%w: Unconstrained with name constraints", ErrInvalidRequest)
	}
	for _, list := range [][]string{s.PermittedDNS, s.ExcludedDNS} {
		for _, d := range list {
			if !validDNSName(strings.TrimPrefix(d, "."), false) {
				return fmt.Errorf("%w: name constraint %q", ErrInvalidRequest, d)
			}
		}
	}
	return nil
}

func caTemplate(subject pkix.Name, notBefore, notAfter time.Time, pathLen int, s Spec) *x509.Certificate {
	t := &x509.Certificate{
		Subject:               subject,
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            pathLen,
		MaxPathLenZero:        pathLen == 0,
		PermittedDNSDomains:   s.PermittedDNS,
		ExcludedDNSDomains:    s.ExcludedDNS,
	}
	t.PermittedDNSDomainsCritical = len(s.PermittedDNS) > 0 || len(s.ExcludedDNS) > 0
	return t
}

// newManaged makes a root and an issuer for one generation. The caller sets
// the state.
func (m *Manager) newManaged(domain string, number int64, s Spec, now time.Time) (genRecord, error) {
	if err := checkSpec(s); err != nil {
		return genRecord{}, err
	}
	if s.Name == "" {
		s.Name = domain
	}
	rootKey, err := newKey()
	if err != nil {
		return genRecord{}, err
	}
	notAfter := now.AddDate(defaultRootYears, 0, 0)
	if s.RootLifetime != 0 {
		notAfter = now.Add(s.RootLifetime)
	}
	tmpl := caTemplate(subject(s.Name, number), now.Add(-backdate), notAfter, managedRootPathLen, s)
	rootDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, rootKey.Public(), rootKey)
	if err != nil {
		return genRecord{}, fmt.Errorf("ca: create root of %q: %w", domain, err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		return genRecord{}, fmt.Errorf("ca: create root of %q: %w", domain, err)
	}
	issuerDER, issuerKey, err := m.newIssuer(domain, number, s, root, rootKey, now)
	if err != nil {
		return genRecord{}, err
	}
	sealedRoot, err := m.sealKey(domain, number, roleRoot, rootKey)
	if err != nil {
		return genRecord{}, err
	}
	return genRecord{
		Number: number, Root: rootDER, Chain: [][]byte{issuerDER},
		RootKey: sealedRoot, IssuerKey: issuerKey, CreatedAt: now, Spec: storedSpec(s),
	}, nil
}

func subject(name string, number int64) pkix.Name {
	return pkix.Name{CommonName: name, OrganizationalUnit: []string{"generation " + strconv.FormatInt(number, 10)}}
}

// newIssuer returns a new issuer certificate and its sealed key.
func (m *Manager) newIssuer(domain string, number int64, s Spec, root *x509.Certificate, rootKey crypto.Signer, now time.Time) (der, sealed []byte, err error) {
	key, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	notAfter := earlier(now.Add(issuerLifetime(s)), root.NotAfter)
	tmpl := caTemplate(subject(s.Name+" issuer", number), now.Add(-backdate), notAfter, 0, s)
	der, err = x509.CreateCertificate(rand.Reader, tmpl, root, key.Public(), rootKey)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: create issuer of %q: %w", domain, err)
	}
	sealed, err = m.sealKey(domain, number, roleIssuer, key)
	if err != nil {
		return nil, nil, err
	}
	return der, sealed, nil
}

// allowsDepth reports whether the path length constraint of c allows n CA
// certificates below it.
func allowsDepth(c *x509.Certificate, n int) bool {
	if c.MaxPathLen < 0 || (c.MaxPathLen == 0 && !c.MaxPathLenZero) {
		return true // no constraint
	}
	return c.MaxPathLen >= n
}

func checkCA(c *x509.Certificate, below int, now time.Time) error {
	switch {
	case c == nil || len(c.Raw) == 0:
		return fmt.Errorf("%w: missing certificate", ErrInvalidCA)
	case !c.BasicConstraintsValid || !c.IsCA:
		return fmt.Errorf("%w: %q is not a CA", ErrInvalidCA, c.Subject)
	case c.KeyUsage != 0 && c.KeyUsage&x509.KeyUsageCertSign == 0:
		return fmt.Errorf("%w: %q may not sign certificates", ErrInvalidCA, c.Subject)
	case !validAt(c, now):
		return fmt.Errorf("%w: %q is not valid now", ErrInvalidCA, c.Subject)
	case len(c.UnhandledCriticalExtensions) > 0:
		return fmt.Errorf("%w: %q has a critical extension that clients may refuse", ErrInvalidCA, c.Subject)
	case !allowsDepth(c, below):
		return fmt.Errorf("%w: path length of %q is %d, need at least %d", ErrInvalidCA, c.Subject, c.MaxPathLen, below)
	}
	return nil
}

// checkExternal checks somebody else's root and the chain from the issuer up
// to it.
func checkExternal(root *x509.Certificate, chain []*x509.Certificate, now time.Time) error {
	if len(chain) == 0 {
		return fmt.Errorf("%w: no issuer: leaves are never signed by a root", ErrInvalidCA)
	}
	// A root with a smaller path length could never cross-sign its successor.
	if err := checkCA(root, max(minExternalRootDepth, len(chain)), now); err != nil {
		return err
	}
	if err := root.CheckSignatureFrom(root); err != nil {
		return fmt.Errorf("%w: the root is not self-signed: %w", ErrInvalidCA, err)
	}
	for i, c := range chain {
		if err := checkCA(c, i, now); err != nil {
			return err
		}
		parent := root
		if i+1 < len(chain) {
			parent = chain[i+1]
		}
		if c.Equal(root) {
			return fmt.Errorf("%w: the chain must not contain the root", ErrInvalidCA)
		}
		if err := c.CheckSignatureFrom(parent); err != nil {
			return fmt.Errorf("%w: %q is not signed by the next certificate: %w", ErrInvalidCA, c.Subject, err)
		}
		if !bytes.Equal(c.RawIssuer, parent.RawSubject) {
			return fmt.Errorf("%w: %q does not name the next certificate as its issuer", ErrInvalidCA, c.Subject)
		}
	}
	// What a client will do with it: an issuer that does not verify for
	// servers would only show once it is active.
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(root)
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: inter, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return fmt.Errorf("%w: the issuer does not verify for servers: %w", ErrInvalidCA, err)
	}
	return nil
}
