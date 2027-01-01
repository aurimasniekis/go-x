package ca

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

type leafKey struct {
	domain, host string
	generation   int64
}

type leafEntry struct {
	key     leafKey
	cert    *tls.Certificate
	renewAt time.Time
}

type flightKey struct {
	leafKey

	version int64
}

type flight struct {
	done chan struct{}
	cert *tls.Certificate
	err  error
}

// errStale says that the domain changed while a leaf was being issued.
var errStale = fmt.Errorf("%w: the domain changed while issuing", ErrConflict)

// Certificate returns the server certificate for one DNS name or address in
// the domain that [WithDomain] maps tenant to, with the chain to send. It is
// what a TLS server's GetCertificate calls.
//
// Leaves are P-256, cached by domain, host and generation and renewed at half
// their life; concurrent calls for one host issue once. The issue continues
// when a caller's ctx ends, for the callers still waiting. If a renewal fails
// while the cached leaf is still valid, the cached one is returned. No leaf
// outlives its issuer or root. The certificate's private key and byte slices
// are shared with other callers and must not be changed.
//
// It returns [ErrInvalidDomain], [ErrInvalidRequest] for a bad host,
// [ErrUnknownDomain], [ErrNoActive], [ErrExpired], [ErrNoKey],
// [ErrNotPermitted], [ErrSigner], [ErrSeal], [ErrConflict] if the domain kept
// changing, the store's or recorder's error, or ctx's error.
func (m *Manager) Certificate(ctx context.Context, tenant, host string) (*tls.Certificate, error) {
	name, isIP, err := normalizeHost(host)
	if err != nil {
		return nil, err
	}
	domain := m.domainFor(tenant)
	for range 3 {
		st, err := m.state(ctx, domain)
		if err != nil {
			return nil, err
		}
		cert, err := m.cached(ctx, st, name, isIP)
		if errors.Is(err, errStale) {
			continue
		}
		return cert, err
	}
	return nil, errStale
}

// cached answers from the cache or joins the one issue for the host.
func (m *Manager) cached(ctx context.Context, st *domainState, host string, isIP bool) (*tls.Certificate, error) {
	g := st.doc.find(Active)
	if g == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoActive, st.doc.Domain)
	}
	key := leafKey{domain: st.doc.Domain, host: host, generation: g.Number}
	now := m.clock()

	m.mu.Lock()
	if m.domains[key.domain] != st {
		m.mu.Unlock()
		return nil, errStale
	}
	var old *tls.Certificate
	if el, ok := m.entries[key]; ok {
		e, _ := el.Value.(*leafEntry)
		if validAt(e.cert.Leaf, now) {
			m.recent.MoveToFront(el)
			if now.Before(e.renewAt) {
				m.mu.Unlock()
				return copyCert(e.cert), nil
			}
			old = e.cert
		}
	}
	fk := flightKey{leafKey: key, version: st.version}
	f := m.flights[fk]
	if f == nil {
		f = &flight{done: make(chan struct{})}
		m.flights[fk] = f
		// The issue serves every waiter, so no single one may cancel it.
		issueCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.issueTimeout)
		go func() {
			defer cancel()
			f.cert, f.err = m.issueCached(issueCtx, st, key, isIP)
			m.mu.Lock()
			delete(m.flights, fk)
			m.mu.Unlock()
			close(f.done)
		}()
	}
	m.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("ca: waiting for a certificate: %w", ctx.Err())
	case <-f.done:
	}
	switch {
	case f.err == nil:
		return copyCert(f.cert), nil
	case old != nil && !errors.Is(f.err, errStale) && m.current(st):
		return copyCert(old), nil
	default:
		return nil, f.err
	}
}

func (m *Manager) current(st *domainState) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.domains[st.doc.Domain] == st
}

func copyCert(c *tls.Certificate) *tls.Certificate {
	out := *c
	out.Certificate = slices.Clone(c.Certificate)
	return &out
}

func (m *Manager) issueCached(ctx context.Context, st *domainState, key leafKey, isIP bool) (*tls.Certificate, error) {
	r := LeafRequest{Domain: key.domain}
	if isIP {
		r.IPs = []string{key.host}
	} else {
		r.DNSNames = []string{key.host}
	}
	cert, err := m.issue(ctx, st, key.generation, r)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.domains[key.domain] != st {
		// Revoked, rotated or renewed meanwhile: do not hand it out.
		return nil, errStale
	}
	now := m.clock()
	e := &leafEntry{key: key, cert: cert, renewAt: now.Add(cert.Leaf.NotAfter.Sub(now) / 2)}
	if el, ok := m.entries[key]; ok {
		el.Value = e
		m.recent.MoveToFront(el)
		return cert, nil
	}
	m.entries[key] = m.recent.PushFront(e)
	for m.recent.Len() > m.cacheSize {
		last, _ := m.recent.Remove(m.recent.Back()).(*leafEntry)
		delete(m.entries, last.key)
	}
	return cert, nil
}

// purgeLocked drops every cached leaf of a domain. m.mu must be held.
func (m *Manager) purgeLocked(domain string) {
	for key, el := range m.entries {
		if key.domain == domain {
			m.recent.Remove(el)
			delete(m.entries, key)
		}
	}
}

// Issue signs one certificate under the active generation of r.Domain,
// without caching it. It is for certificates with several names, client
// certificates and callers that keep their own key.
//
// With a nil PublicKey, a P-256 key is made and returned in the certificate;
// otherwise the certificate has no private key. NotBefore and NotAfter are
// optional and only narrow the validity: it starts at most five minutes in
// the past and ends at most the leaf lifetime from now, and never after the
// issuer or root. DNSNames may start with a "*." label.
//
// It returns the errors of [Manager.Certificate].
func (m *Manager) Issue(ctx context.Context, r LeafRequest) (*tls.Certificate, error) {
	st, err := m.state(ctx, r.Domain)
	if err != nil {
		return nil, err
	}
	g := st.doc.find(Active)
	if g == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoActive, r.Domain)
	}
	cert, err := m.issue(ctx, st, g.Number, r)
	if err != nil {
		return nil, err
	}
	if !m.current(st) {
		return nil, errStale
	}
	return cert, nil
}

// issue signs, checks and records one leaf of generation number.
func (m *Manager) issue(ctx context.Context, st *domainState, number int64, r LeafRequest) (*tls.Certificate, error) {
	r, err := normalizeRequest(r)
	if err != nil {
		return nil, err
	}
	certs := st.certs[number]
	issuer, root := certs.chain[0], certs.root
	now := m.clock()
	if !validAt(issuer, now) || !validAt(root, now) {
		return nil, fmt.Errorf("%w: generation %d of %q", ErrExpired, number, r.Domain)
	}

	notBefore := later(now.Add(-backdate), issuer.NotBefore)
	if !r.NotBefore.IsZero() {
		notBefore = later(notBefore, r.NotBefore.UTC().Truncate(time.Second))
	}
	notAfter := earlier(earlier(now.Add(m.leafLife), issuer.NotAfter), root.NotAfter)
	for _, c := range certs.chain {
		notAfter = earlier(notAfter, c.NotAfter)
	}
	if !r.NotAfter.IsZero() {
		notAfter = earlier(notAfter, r.NotAfter.UTC().Truncate(time.Second))
	}
	if !notAfter.After(notBefore) || !notAfter.After(now) {
		return nil, fmt.Errorf("%w: empty validity", ErrInvalidRequest)
	}
	r.NotBefore, r.NotAfter = notBefore, notAfter

	var private crypto.PrivateKey
	if r.PublicKey == nil {
		key, err := newKey()
		if err != nil {
			return nil, err
		}
		private, r.PublicKey = key, key.Public()
	}

	signing, err := m.signing(ctx, st, number)
	if err != nil {
		return nil, err
	}
	var der []byte
	refused := ErrNotPermitted
	if signing.signer != nil {
		refused = ErrSigner
		der, err = signRemote(ctx, signing.signer, r, certs)
	} else {
		der, err = signLocal(r, issuer, signing.key)
	}
	if err != nil {
		return nil, err
	}
	leaf, err := checkLeaf(der, r, certs, now)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", refused, err)
	}

	chain := [][]byte{leaf.Raw}
	for _, c := range certs.chain {
		chain = append(chain, c.Raw)
	}
	if certs.cross != nil && validAt(certs.cross, now) {
		chain = append(chain, certs.cross.Raw)
	}
	if err := m.recordIssue(ctx, r, number, leaf); err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: chain, PrivateKey: private, Leaf: leaf}, nil
}

func (m *Manager) recordIssue(ctx context.Context, r LeafRequest, number int64, leaf *x509.Certificate) error {
	err := m.rec.Record(ctx, audit.Event{
		Action: "ca.certificate.issue",
		Target: audit.Target{Kind: "ca", ID: r.Domain},
		Details: map[string]any{
			"hosts":      slices.Concat(r.DNSNames, r.IPs, r.URIs),
			"serial":     leaf.SerialNumber.Text(16),
			"generation": number,
			"expires_at": leaf.NotAfter.Format(time.RFC3339),
		},
	})
	if err == nil {
		return nil
	}
	if m.strict {
		return fmt.Errorf("ca: certificate not recorded: %w", err)
	}
	m.lost.Add(1)
	return nil
}

func signLocal(r LeafRequest, issuer *x509.Certificate, key crypto.Signer) ([]byte, error) {
	usage := x509.ExtKeyUsageServerAuth
	if r.Client {
		usage = x509.ExtKeyUsageClientAuth
	}
	tmpl := &x509.Certificate{
		NotBefore:             r.NotBefore,
		NotAfter:              r.NotAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		BasicConstraintsValid: true,
		DNSNames:              r.DNSNames,
	}
	for _, names := range [][]string{r.DNSNames, r.IPs} {
		if len(names) > 0 && len(names[0]) <= 64 && tmpl.Subject.CommonName == "" {
			tmpl.Subject = pkix.Name{CommonName: names[0]}
		}
	}
	for _, ip := range r.IPs {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP(ip))
	}
	for _, raw := range r.URIs {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: URI", ErrInvalidRequest)
		}
		tmpl.URIs = append(tmpl.URIs, u)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, issuer, r.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("ca: sign certificate: %w", err)
	}
	return der, nil
}

// signRemote asks a Signer and returns the leaf. Anything else it returns
// must already be in the chain.
func signRemote(ctx context.Context, signer Signer, r LeafRequest, certs *genCerts) ([]byte, error) {
	ask := r
	ask.DNSNames, ask.IPs, ask.URIs = slices.Clone(r.DNSNames), slices.Clone(r.IPs), slices.Clone(r.URIs)
	chain, err := signer.Sign(ctx, ask)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	if len(chain) == 0 {
		return nil, fmt.Errorf("%w: no certificate", ErrSigner)
	}
	for _, der := range chain[1:] {
		if !slices.ContainsFunc(certs.chain, func(c *x509.Certificate) bool { return bytes.Equal(c.Raw, der) }) {
			return nil, fmt.Errorf("%w: unexpected certificate in the chain", ErrSigner)
		}
	}
	return chain[0], nil
}

// errWrongLeaf is wrapped in ErrSigner or ErrNotPermitted.
var errWrongLeaf = errors.New("unexpected certificate")

// checkLeaf checks that der is what r asked for and that clients which trust
// the generation's root accept it.
func checkLeaf(der []byte, r LeafRequest, certs *genCerts, now time.Time) (*x509.Certificate, error) {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	usage := x509.ExtKeyUsageServerAuth
	if r.Client {
		usage = x509.ExtKeyUsageClientAuth
	}
	ips := make([]string, 0, len(leaf.IPAddresses))
	for _, ip := range leaf.IPAddresses {
		addr, ok := parseIP(ip.String())
		if !ok {
			return nil, fmt.Errorf("%w: bad address", errWrongLeaf)
		}
		ips = append(ips, addr.String())
	}
	uris := make([]string, 0, len(leaf.URIs))
	for _, u := range leaf.URIs {
		uris = append(uris, u.String())
	}
	issuer := certs.chain[0]
	switch {
	case !samePublicKey(r.PublicKey, leaf.PublicKey):
		return nil, fmt.Errorf("%w: wrong public key", errWrongLeaf)
	case !sameNames(leaf.DNSNames, r.DNSNames) || !sameNames(ips, r.IPs) || !sameNames(uris, r.URIs) ||
		len(leaf.EmailAddresses) > 0:
		return nil, fmt.Errorf("%w: wrong names", errWrongLeaf)
	case leaf.NotBefore.Before(r.NotBefore) || leaf.NotAfter.After(r.NotAfter) || !validAt(leaf, now):
		return nil, fmt.Errorf("%w: wrong validity", errWrongLeaf)
	case leaf.IsCA || leaf.KeyUsage&(x509.KeyUsageCertSign|x509.KeyUsageCRLSign) != 0:
		return nil, fmt.Errorf("%w: leaf may sign certificates", errWrongLeaf)
	case !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{usage}) || len(leaf.UnknownExtKeyUsage) > 0:
		return nil, fmt.Errorf("%w: wrong key usage", errWrongLeaf)
	case !bytes.Equal(leaf.RawIssuer, issuer.RawSubject) || leaf.CheckSignatureFrom(issuer) != nil:
		return nil, fmt.Errorf("%w: wrong issuer", errWrongLeaf)
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(certs.root)
	for _, c := range certs.chain {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: inter, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{usage},
	}); err != nil {
		return nil, fmt.Errorf("verify: %w", err)
	}
	return leaf, nil
}

// sameNames compares two lists as multisets, DNS names without case.
func sameNames(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
