package catest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"net"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
)

// Signer is somebody else's CA: a root, an issuer below it, and a ca.Signer
// that signs what it is asked to. It applies no limits of its own, which a
// real signer must. Set the fields before using it.
type Signer struct {
	Root   *x509.Certificate
	Issuer *x509.Certificate

	// IssuerKey is the key of Issuer, for ca.External.Key.
	IssuerKey *ecdsa.PrivateKey

	// Alter, when set, changes each request before it is signed, to make a
	// signer that answers with something else than asked.
	Alter func(r *ca.LeafRequest)

	// Template, when set, changes each certificate before it is signed, to
	// make a signer that adds what nobody asked for.
	Template func(t *x509.Certificate)

	// Err, when set, is returned by Sign.
	Err error

	calls atomic.Int64
}

// NewSigner returns a Signer whose certificates are valid from an hour before
// now for ten years (the root) and one year (the issuer). The root allows a
// path length of 2.
func NewSigner(now time.Time) (*Signer, error) {
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("catest: root key: %w", err)
	}
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("catest: issuer key: %w", err)
	}
	tmpl := func(name string, notAfter time.Time, pathLen int) *x509.Certificate {
		return &x509.Certificate{
			Subject:   pkix.Name{CommonName: name},
			NotBefore: now.Add(-time.Hour), NotAfter: notAfter,
			KeyUsage:              x509.KeyUsageCertSign,
			BasicConstraintsValid: true, IsCA: true,
			MaxPathLen: pathLen, MaxPathLenZero: pathLen == 0,
		}
	}
	create := func(t, parent *x509.Certificate, pub crypto.PublicKey, key crypto.Signer) (*x509.Certificate, error) {
		der, err := x509.CreateCertificate(rand.Reader, t, parent, pub, key)
		if err != nil {
			return nil, fmt.Errorf("catest: create certificate: %w", err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("catest: parse certificate: %w", err)
		}
		return cert, nil
	}
	rootTmpl := tmpl("catest external root", now.AddDate(10, 0, 0), 2)
	root, err := create(rootTmpl, rootTmpl, rootKey.Public(), rootKey)
	if err != nil {
		return nil, err
	}
	issuer, err := create(tmpl("catest external issuer", now.AddDate(1, 0, 0), 0), root, issuerKey.Public(), rootKey)
	if err != nil {
		return nil, err
	}
	return &Signer{Root: root, Issuer: issuer, IssuerKey: issuerKey}, nil
}

// External returns the CA with this Signer doing the signing, for
// ca.Manager.Adopt.
func (s *Signer) External() ca.External {
	return ca.External{Root: s.Root, Chain: []*x509.Certificate{s.Issuer}, Signer: s}
}

// Calls returns how often Sign was called.
func (s *Signer) Calls() int { return int(s.calls.Load()) }

// Sign implements ca.Signer. It returns the leaf and the issuer.
func (s *Signer) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
	s.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("catest: sign: %w", err)
	}
	if s.Err != nil {
		return nil, s.Err
	}
	if s.Alter != nil {
		s.Alter(&r)
	}
	usage := x509.ExtKeyUsageServerAuth
	if r.Client {
		usage = x509.ExtKeyUsageClientAuth
	}
	t := &x509.Certificate{
		NotBefore: r.NotBefore, NotAfter: r.NotAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
		DNSNames:              r.DNSNames,
	}
	for _, ip := range r.IPs {
		t.IPAddresses = append(t.IPAddresses, net.ParseIP(ip))
	}
	for _, raw := range r.URIs {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("catest: URI: %w", err)
		}
		t.URIs = append(t.URIs, u)
	}
	if s.Template != nil {
		s.Template(t)
	}
	der, err := x509.CreateCertificate(rand.Reader, t, s.Issuer, r.PublicKey, s.IssuerKey)
	if err != nil {
		return nil, fmt.Errorf("catest: sign: %w", err)
	}
	return [][]byte{der, s.Issuer.Raw}, nil
}
