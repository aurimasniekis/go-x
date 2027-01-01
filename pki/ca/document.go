package ca

import (
	"bytes"
	"context"
	"crypto"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

// documentFormat is the format number of the stored JSON document. A reader
// refuses unknown fields, so any change to the stored shape raises it.
const documentFormat = 1

// The roles a sealed key is bound to.
const (
	roleRoot    = "root"
	roleIssuer  = "issuer"
	roleRequest = "request"
)

type document struct {
	Format   int            `json:"format"`
	Domain   string         `json:"domain"`
	Sequence uint64         `json:"sequence"`
	MaxLeaf  time.Duration  `json:"max_leaf,omitempty"`
	Gens     []genRecord    `json:"generations,omitempty"`
	Request  *requestRecord `json:"request,omitempty"`
}

type genRecord struct {
	Number   int64    `json:"number"`
	State    State    `json:"state"`
	External bool     `json:"external,omitempty"`
	Root     []byte   `json:"root"`
	Chain    [][]byte `json:"chain"` // issuer first, without the cross certificate
	Cross    []byte   `json:"cross,omitempty"`
	// CrossFrom is the number of the generation whose root signed a cross
	// certificate for this one. It stays when Cross goes: copies of the
	// certificate may exist outside.
	CrossFrom int64 `json:"cross_from,omitempty"`
	// RevokedWith is the number of the generation whose revocation revoked
	// this one.
	RevokedWith int64     `json:"revoked_with,omitempty"`
	RootKey     []byte    `json:"root_key,omitempty"`
	IssuerKey   []byte    `json:"issuer_key,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ActivatedAt time.Time `json:"activated_at,omitzero"`
	RetiringAt  time.Time `json:"retiring_at,omitzero"`
	Spec        specDoc   `json:"spec,omitzero"`
}

// specDoc is how a Spec is stored: the names here are the format, so that the
// public type can change without it.
type specDoc struct {
	Name           string        `json:"name,omitempty"`
	RootLifetime   time.Duration `json:"root_lifetime,omitempty"`
	IssuerLifetime time.Duration `json:"issuer_lifetime,omitempty"`
	PermittedDNS   []string      `json:"permitted_dns,omitempty"`
	ExcludedDNS    []string      `json:"excluded_dns,omitempty"`
}

func storedSpec(s Spec) specDoc {
	return specDoc{s.Name, s.RootLifetime, s.IssuerLifetime, s.PermittedDNS, s.ExcludedDNS}
}

func (d specDoc) spec() Spec {
	return Spec{
		Name: d.Name, RootLifetime: d.RootLifetime, IssuerLifetime: d.IssuerLifetime,
		PermittedDNS: d.PermittedDNS, ExcludedDNS: d.ExcludedDNS,
	}
}

type requestRecord struct {
	Key       []byte    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
}

// trusted reports whether the generation's root is in the bundle.
func (g *genRecord) trusted() bool {
	return g.State == Announced || g.State == Active || g.State == Retiring
}

func (d *document) find(state State) *genRecord {
	for i := range d.Gens {
		if d.Gens[i].State == state {
			return &d.Gens[i]
		}
	}
	return nil
}

func (d *document) number(n int64) *genRecord {
	for i := range d.Gens {
		if d.Gens[i].Number == n {
			return &d.Gens[i]
		}
	}
	return nil
}

func (d *document) next() int64 {
	var n int64
	for i := range d.Gens {
		n = max(n, d.Gens[i].Number)
	}
	return n + 1
}

// clone returns a copy whose records can be changed. The byte slices are
// shared and must be replaced, not written to.
func (d *document) clone() *document {
	c := *d
	c.Gens = slices.Clone(d.Gens)
	return &c
}

func aad(domain string, number int64, role string) []byte {
	var out []byte
	for _, p := range []string{"pki/ca", domain, strconv.FormatInt(number, 10), role} {
		out = strconv.AppendInt(out, int64(len(p)), 10)
		out = append(out, ':')
		out = append(out, p...)
	}
	return out
}

func (m *Manager) sealKey(domain string, number int64, role string, key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("%w: %s key: %w", ErrSeal, role, err)
	}
	sealed, err := m.sealer.Seal(aad(domain, number, role), der)
	if err != nil {
		return nil, fmt.Errorf("%w: %s key of generation %d of %q: %w", ErrSeal, role, number, domain, err)
	}
	return sealed, nil
}

func (m *Manager) openKey(domain string, number int64, role string, sealed []byte) (crypto.Signer, error) {
	der, err := m.sealer.Open(aad(domain, number, role), sealed)
	if err != nil {
		return nil, fmt.Errorf("%w: %s key of generation %d of %q: %w", ErrSeal, role, number, domain, err)
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("%w: %s key of generation %d of %q is not a private key", ErrCorrupt, role, number, domain)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("%w: %s key of generation %d of %q cannot sign", ErrCorrupt, role, number, domain)
	}
	return signer, nil
}

// domainState is one loaded document with what was parsed and opened from it.
// The document and certificates never change after the load.
type domainState struct {
	doc     *document
	version int64
	certs   map[int64]*genCerts
	// loadedAt is when the store last returned this version; Manager.mu
	// guards it.
	loadedAt time.Time

	mu   sync.Mutex
	keys map[int64]signingKey // signing keys of the issuers, by generation
}

type genCerts struct {
	root  *x509.Certificate
	chain []*x509.Certificate
	cross *x509.Certificate
}

type signingKey struct {
	key    crypto.Signer
	signer Signer
}

// parse reads a stored document and opens the issuer keys of the generations
// that are still trusted, so that a wrong Sealer or a moved key fails here.
// Root keys stay sealed until a renewal or an announcement needs them.
func (m *Manager) parse(domain string, raw []byte, version int64) (*domainState, error) {
	d := &document{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(d); err != nil {
		return nil, fmt.Errorf("%w: %q: %w", ErrCorrupt, domain, err)
	}
	if d.Format != documentFormat || d.Domain != domain {
		return nil, fmt.Errorf("%w: %q: wrong format or domain", ErrCorrupt, domain)
	}
	st := &domainState{doc: d, version: version, certs: map[int64]*genCerts{}, keys: map[int64]signingKey{}}
	active := 0
	for i := range d.Gens {
		g := &d.Gens[i]
		if g.Number < 1 || st.certs[g.Number] != nil {
			return nil, fmt.Errorf("%w: %q: bad generation numbers", ErrCorrupt, domain)
		}
		switch g.State {
		case Active:
			active++
		case Announced, Retiring, Retired, Revoked:
		default:
			return nil, fmt.Errorf("%w: %q: unknown state", ErrCorrupt, domain)
		}
		c, err := parseCerts(g)
		if err != nil {
			return nil, fmt.Errorf("%w: %q: generation %d: %w", ErrCorrupt, domain, g.Number, err)
		}
		st.certs[g.Number] = c
		if !g.trusted() || g.IssuerKey == nil {
			continue
		}
		key, err := m.openKey(domain, g.Number, roleIssuer, g.IssuerKey)
		if err != nil {
			return nil, err
		}
		if !samePublicKey(key.Public(), c.chain[0].PublicKey) {
			return nil, fmt.Errorf("%w: %q: generation %d: key does not match issuer", ErrCorrupt, domain, g.Number)
		}
		st.keys[g.Number] = signingKey{key: key}
	}
	if active > 1 {
		return nil, fmt.Errorf("%w: %q: more than one active generation", ErrCorrupt, domain)
	}
	return st, nil
}

func parseCerts(g *genRecord) (*genCerts, error) {
	if len(g.Chain) == 0 {
		return nil, fmt.Errorf("%w: no issuer", ErrInvalidCA)
	}
	c := &genCerts{}
	var err error
	if c.root, err = x509.ParseCertificate(g.Root); err != nil {
		return nil, fmt.Errorf("root: %w", err)
	}
	for _, der := range g.Chain {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("chain: %w", err)
		}
		c.chain = append(c.chain, cert)
	}
	if g.Cross != nil {
		if c.cross, err = x509.ParseCertificate(g.Cross); err != nil {
			return nil, fmt.Errorf("cross certificate: %w", err)
		}
	}
	return c, nil
}

func publicGeneration(g *genRecord) (Generation, error) {
	c, err := parseCerts(g)
	if err != nil {
		return Generation{}, fmt.Errorf("%w: generation %d: %w", ErrCorrupt, g.Number, err)
	}
	out := Generation{
		Number: g.Number, State: g.State, Root: c.root, Issuer: c.chain[0], Chain: c.chain,
		CreatedAt: g.CreatedAt, ActivatedAt: g.ActivatedAt, RetiringAt: g.RetiringAt, External: g.External,
	}
	if c.cross != nil {
		out.Chain = append(out.Chain, c.cross)
	}
	return out, nil
}

// signing returns the key or Signer of a generation's issuer.
func (m *Manager) signing(ctx context.Context, st *domainState, number int64) (signingKey, error) {
	st.mu.Lock()
	k, ok := st.keys[number]
	st.mu.Unlock()
	if ok {
		return k, nil
	}
	domain, issuer := st.doc.Domain, st.certs[number].chain[0]
	m.mu.Lock()
	given := m.adopted[adoptedKey{domain, string(issuer.Raw)}]
	m.mu.Unlock()
	if given != nil {
		k = *given
	} else {
		if m.externalKeys == nil {
			return signingKey{}, fmt.Errorf("%w: generation %d of %q", ErrNoKey, number, domain)
		}
		copied, err := x509.ParseCertificate(issuer.Raw)
		if err != nil {
			return signingKey{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		k.key, k.signer, err = m.externalKeys(ctx, domain, copied)
		if err != nil {
			return signingKey{}, fmt.Errorf("%w: generation %d of %q: %w", ErrNoKey, number, domain, err)
		}
		if (k.key == nil) == (k.signer == nil) {
			return signingKey{}, fmt.Errorf("%w: generation %d of %q: want exactly one of key and signer", ErrNoKey, number, domain)
		}
		if k.key != nil && !samePublicKey(k.key.Public(), issuer.PublicKey) {
			return signingKey{}, fmt.Errorf("%w: generation %d of %q: key does not match issuer", ErrNoKey, number, domain)
		}
	}
	st.mu.Lock()
	st.keys[number] = k
	st.mu.Unlock()
	return k, nil
}
