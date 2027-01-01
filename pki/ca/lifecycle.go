package ca

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// retireMargin is waited on top of the longest leaf lifetime before a
// generation is retired. It covers processes that reload late.
const retireMargin = time.Hour

// change is the state a lifecycle method starts from and what it will save.
type change struct {
	domain  string
	version int64
	doc     *document // a copy that may be changed
	st      *domainState
}

// begin returns the change for a domain. With create, an unknown domain is
// an empty document.
func (m *Manager) begin(ctx context.Context, domain string, create bool) (*change, error) {
	st, err := m.state(ctx, domain)
	switch {
	case create && errors.Is(err, ErrUnknownDomain):
		return &change{domain: domain, doc: &document{Format: documentFormat, Domain: domain}}, nil
	case err != nil:
		return nil, err
	}
	return &change{domain: domain, version: st.version, doc: st.doc.clone(), st: st}, nil
}

// commit records the event and saves the document: the one write that makes
// the change happen.
func (m *Manager) commit(ctx context.Context, c *change, action, reason string, details map[string]any) error {
	c.doc.Sequence++
	c.doc.MaxLeaf = max(c.doc.MaxLeaf, m.leafLife)
	raw, err := json.Marshal(c.doc)
	if err != nil {
		return fmt.Errorf("ca: encode %q: %w", c.domain, err)
	}
	ev := audit.Event{
		Action:  action,
		Target:  audit.Target{Kind: "ca", ID: c.domain},
		Reason:  reason,
		Details: details,
	}
	if err := m.rec.Record(ctx, ev); err != nil {
		return fmt.Errorf("ca: %s %q not recorded, nothing changed: %w", action, c.domain, err)
	}
	if err := m.store.Save(ctx, c.domain, raw, c.version); err != nil {
		// A failed save may still have written, such as when only the sync
		// after it failed: read the store again before issuing anything.
		if !errors.Is(err, ErrConflict) {
			m.evict(c.domain)
		}
		ev.Outcome = audit.OutcomeFailure
		ev.Reason = "save failed"
		if recErr := m.rec.Record(ctx, ev); recErr != nil {
			m.lost.Add(1)
		}
		return fmt.Errorf("ca: save %q: %w", c.domain, err)
	}
	// The change is made: what it replaced must not come back, not even from a
	// read that was already on its way. If it cannot be read back, forget the
	// domain so that the next use reads it.
	m.mu.Lock()
	m.replaced[c.domain] = max(m.replaced[c.domain], c.version)
	m.mu.Unlock()
	if _, err := m.load(context.WithoutCancel(ctx), c.domain); err != nil {
		m.evict(c.domain)
	}
	return nil
}

// addable reports whether another generation may be added.
func addable(d *document) error {
	if d.find(Announced) != nil {
		return fmt.Errorf("%w: a generation is announced already", ErrState)
	}
	if d.find(Active) != nil && d.find(Retiring) != nil {
		return fmt.Errorf("%w: a generation is still retiring", ErrState)
	}
	return nil
}

// Create makes the first generation of a managed domain, a new root and
// issuer, and activates it. A zero Spec is usable. It returns
// [ErrInvalidDomain], [ErrInvalidRequest], [ErrExists] if the domain has a
// generation, [ErrSeal], [ErrConflict], or the store's or recorder's error.
func (m *Manager) Create(ctx context.Context, domain string, s Spec) (Generation, error) {
	c, err := m.begin(ctx, domain, true)
	if err != nil {
		return Generation{}, err
	}
	if len(c.doc.Gens) > 0 {
		return Generation{}, fmt.Errorf("%w: %q", ErrExists, domain)
	}
	now := m.clock()
	g, err := m.newManaged(domain, 1, s, now)
	if err != nil {
		return Generation{}, err
	}
	g.State, g.ActivatedAt = Active, now
	return m.add(ctx, c, g, "ca.create")
}

// Announce adds a new managed root to the bundle; it signs nothing until
// [Manager.Activate]. If the active generation is managed, its root signs the
// new one's key too, and that cross certificate is sent with the new leaves,
// so that clients which only know the old root accept them.
//
// It returns the errors of Create except ErrExists, [ErrUnknownDomain], and
// [ErrState] if a generation is announced already or one is still retiring
// beside an active one.
func (m *Manager) Announce(ctx context.Context, domain string, s Spec) (Generation, error) {
	c, err := m.begin(ctx, domain, false)
	if err != nil {
		return Generation{}, err
	}
	if err := addable(c.doc); err != nil {
		return Generation{}, err
	}
	now := m.clock()
	g, err := m.newManaged(domain, c.doc.next(), s, now)
	if err != nil {
		return Generation{}, err
	}
	g.State = Announced
	if old := c.doc.find(Active); old != nil && old.RootKey != nil {
		if err := m.crossSign(domain, old, c.st.certs[old.Number].root, &g, now); err != nil {
			return Generation{}, err
		}
	}
	return m.add(ctx, c, g, "ca.announce")
}

func (m *Manager) crossSign(domain string, old *genRecord, oldRoot *x509.Certificate, g *genRecord, now time.Time) error {
	if !validAt(oldRoot, now) {
		return nil // nobody can verify through an expired root
	}
	key, err := m.openKey(domain, old.Number, roleRoot, old.RootKey)
	if err != nil {
		return err
	}
	root, err := x509.ParseCertificate(g.Root)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	tmpl := caTemplate(root.Subject, root.NotBefore, earlier(root.NotAfter, oldRoot.NotAfter), 1, g.Spec)
	tmpl.SubjectKeyId = root.SubjectKeyId
	der, err := x509.CreateCertificate(rand.Reader, tmpl, oldRoot, root.PublicKey, key)
	if err != nil {
		return fmt.Errorf("ca: cross-sign %q: %w", domain, err)
	}
	g.Cross, g.CrossFrom = der, old.Number
	return nil
}

// add appends a generation to the change and commits it.
func (m *Manager) add(ctx context.Context, c *change, g genRecord, action string) (Generation, error) {
	c.doc.Gens = append(c.doc.Gens, g)
	out, err := publicGeneration(&g)
	if err != nil {
		return Generation{}, err
	}
	details := certDetails(g.Number, out.Root, out.Issuer)
	details["state"] = string(g.State)
	if err := m.commit(ctx, c, action, "", details); err != nil {
		return Generation{}, err
	}
	return out, nil
}

func certDetails(number int64, root, issuer *x509.Certificate) map[string]any {
	return map[string]any{
		"generation":    number,
		"root_serial":   root.SerialNumber.Text(16),
		"issuer_serial": issuer.SerialNumber.Text(16),
	}
}

// RenewIssuer replaces the issuer of the active generation with a new key and
// certificate under the same root. Leaves issued before stay valid.
// [Manager.Maintain] does this when less than half of Spec.IssuerLifetime
// remains.
//
// It returns [ErrUnknownDomain], [ErrNoActive], [ErrExternal], [ErrExpired]
// if the root is not valid now, [ErrSeal], [ErrConflict], or the store's or
// recorder's error.
func (m *Manager) RenewIssuer(ctx context.Context, domain string) (Generation, error) {
	c, err := m.begin(ctx, domain, false)
	if err != nil {
		return Generation{}, err
	}
	g := c.doc.find(Active)
	if g == nil {
		return Generation{}, fmt.Errorf("%w: %q", ErrNoActive, domain)
	}
	return m.renew(ctx, c, g)
}

func (m *Manager) renew(ctx context.Context, c *change, g *genRecord) (Generation, error) {
	if g.External || g.RootKey == nil {
		return Generation{}, fmt.Errorf("%w: %q", ErrExternal, c.domain)
	}
	now := m.clock()
	root := c.st.certs[g.Number].root
	if !validAt(root, now) {
		return Generation{}, fmt.Errorf("%w: root of %q", ErrExpired, c.domain)
	}
	rootKey, err := m.openKey(c.domain, g.Number, roleRoot, g.RootKey)
	if err != nil {
		return Generation{}, err
	}
	der, sealed, err := m.newIssuer(c.domain, g.Number, g.Spec, root, rootKey, now)
	if err != nil {
		return Generation{}, err
	}
	g.Chain, g.IssuerKey = [][]byte{der}, sealed
	out, err := publicGeneration(g)
	if err != nil {
		return Generation{}, err
	}
	if err := m.commit(ctx, c, "ca.issuer.renew", "", certDetails(g.Number, out.Root, out.Issuer)); err != nil {
		return Generation{}, err
	}
	return out, nil
}

// Activate makes an announced generation the one that signs; the previous
// active one becomes retiring. It returns [ErrUnknownDomain],
// [ErrUnknownGeneration], [ErrState] if number is not announced,
// [ErrTooEarly] before the minimum announce time, [ErrExpired],
// [ErrNotConfirmed], [ErrConflict], or the store's or recorder's error.
func (m *Manager) Activate(ctx context.Context, domain string, number int64) error {
	c, g, err := m.beginAt(ctx, domain, number)
	if err != nil {
		return err
	}
	if g.State != Announced {
		return fmt.Errorf("%w: generation %d is %s", ErrState, number, g.State)
	}
	now := m.clock()
	if now.Before(g.CreatedAt.Add(m.minAnnounce)) {
		return fmt.Errorf("%w: generation %d was announced less than %s ago", ErrTooEarly, number, m.minAnnounce)
	}
	certs := c.st.certs[number]
	if !validAt(certs.root, now) || !validAt(certs.chain[0], now) {
		return fmt.Errorf("%w: generation %d", ErrExpired, number)
	}
	if m.activateCheck != nil {
		if err := m.activateCheck(ctx, domain, number); err != nil {
			return fmt.Errorf("%w: %w", ErrNotConfirmed, err)
		}
	}
	if old := c.doc.find(Active); old != nil {
		old.State, old.RetiringAt = Retiring, m.clock()
	}
	g.State, g.ActivatedAt = Active, m.clock()
	return m.commit(ctx, c, "ca.activate", "", map[string]any{"generation": number})
}

func (m *Manager) beginAt(ctx context.Context, domain string, number int64) (*change, *genRecord, error) {
	c, err := m.begin(ctx, domain, false)
	if err != nil {
		return nil, nil, err
	}
	g := c.doc.number(number)
	if g == nil {
		return nil, nil, fmt.Errorf("%w: %d of %q", ErrUnknownGeneration, number, domain)
	}
	return c, g, nil
}

// Retire takes a retiring generation out of the bundle and deletes its keys
// from the document (older versions and backups of the store may still have
// them). It is refused with [ErrTooEarly] until the longest leaf lifetime
// plus an hour has passed since the generation stopped being active, and with
// [ErrNotConfirmed] while a cross certificate signed by its root is in use
// and the retire check (see [WithRetireCheck]) has not confirmed.
//
// It also returns [ErrUnknownDomain], [ErrUnknownGeneration], [ErrState] if
// number is not retiring, [ErrConflict], or the store's or recorder's error.
func (m *Manager) Retire(ctx context.Context, domain string, number int64) error {
	c, g, err := m.beginAt(ctx, domain, number)
	if err != nil {
		return err
	}
	if g.State != Retiring {
		return fmt.Errorf("%w: generation %d is %s", ErrState, number, g.State)
	}
	due := g.RetiringAt.Add(max(c.doc.MaxLeaf, m.leafLife) + retireMargin)
	if m.clock().Before(due) {
		return fmt.Errorf("%w: generation %d can be retired at %s", ErrTooEarly, number, due.Format(time.RFC3339))
	}
	for i := range c.doc.Gens {
		next := &c.doc.Gens[i]
		if next.CrossFrom != number || !next.trusted() {
			continue
		}
		if m.retireCheck == nil {
			return fmt.Errorf("%w: generation %d is cross-signed and no retire check is set", ErrNotConfirmed, number)
		}
		if err := m.retireCheck(ctx, domain, number, next.CreatedAt); err != nil {
			return fmt.Errorf("%w: %w", ErrNotConfirmed, err)
		}
	}
	drop(c.doc, g, Retired)
	return m.commit(ctx, c, "ca.retire", "", map[string]any{"generation": number})
}

// drop takes a generation out of the bundle: its keys go, and so do the
// cross certificates its root signed.
func drop(d *document, g *genRecord, state State) {
	g.State, g.RootKey, g.IssuerKey = state, nil, nil
	for i := range d.Gens {
		if d.Gens[i].CrossFrom == g.Number {
			d.Gens[i].Cross, d.Gens[i].CrossFrom = nil, 0
		}
	}
}

// Revoke is for a compromised generation: its root leaves the bundle, its
// keys are deleted and its cached leaves are dropped at once. After revoking
// the active generation the domain issues nothing until another one is
// activated (Announce or Adopt, then Activate). Clients that already trust
// the root keep trusting it until they read their trust store again; there is
// no CRL or OCSP.
//
// reason is kept in the audit event; put no secret in it. Revoke returns
// [ErrUnknownDomain], [ErrUnknownGeneration], [ErrState] if the generation is
// retired or revoked, [ErrConflict], or the store's or recorder's error. With
// ErrConflict, Reload and call it again.
func (m *Manager) Revoke(ctx context.Context, domain string, number int64, reason string) error {
	c, g, err := m.beginAt(ctx, domain, number)
	if err != nil {
		return err
	}
	if !g.trusted() {
		return fmt.Errorf("%w: generation %d is %s", ErrState, number, g.State)
	}
	was := g.State
	drop(c.doc, g, Revoked)
	return m.commit(ctx, c, "ca.revoke", reason, map[string]any{"generation": number, "was": string(was)})
}

// Maintain does what is due in every domain of the store: it reloads the
// domain, renews the issuer of an active or announced managed generation once
// less than half its lifetime remains, and retires a retiring generation that
// [Manager.Retire] would accept. Call it from a periodic job, at least every
// hour. One domain's failure does not stop the others; the errors are joined.
// A retirement that is too early or not confirmed is not an error.
func (m *Manager) Maintain(ctx context.Context) error {
	domains, err := m.store.Domains(ctx)
	if err != nil {
		return fmt.Errorf("ca: list domains: %w", err)
	}
	var errs []error
	for _, domain := range domains {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := m.maintain(ctx, domain); err != nil {
			errs = append(errs, fmt.Errorf("ca: maintain %q: %w", domain, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) maintain(ctx context.Context, domain string) error {
	if err := m.Reload(ctx, domain); err != nil {
		return err
	}
	st, err := m.state(ctx, domain)
	if err != nil {
		return err
	}
	var errs []error
	for i := range st.doc.Gens {
		g := &st.doc.Gens[i]
		switch g.State {
		case Active, Announced:
			if m.renewalDue(st, g) {
				errs = append(errs, m.renewNumber(ctx, domain, g.Number))
			}
		case Retiring:
			err := m.Retire(ctx, domain, g.Number)
			if !errors.Is(err, ErrTooEarly) && !errors.Is(err, ErrNotConfirmed) {
				errs = append(errs, err)
			}
		case Retired, Revoked:
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) renewalDue(st *domainState, g *genRecord) bool {
	if g.External || g.RootKey == nil {
		return false
	}
	c, now := st.certs[g.Number], m.clock()
	// Near the end of the root a new issuer would not last longer.
	return c.chain[0].NotAfter.Sub(now) < issuerLifetime(g.Spec)/2 &&
		c.chain[0].NotAfter.Before(c.root.NotAfter) && validAt(c.root, now)
}

func (m *Manager) renewNumber(ctx context.Context, domain string, number int64) error {
	c, g, err := m.beginAt(ctx, domain, number)
	if err != nil {
		return err
	}
	_, err = m.renew(ctx, c, g)
	return err
}

// Adopt adds a CA whose root belongs to somebody else. In a domain without
// generations it is active at once; otherwise it is announced, and
// [Manager.Activate] switches to it. This is also how such a domain rotates
// its issuer or root.
//
// Root must be a self-signed CA certificate that allows a path length of at
// least 2 (or sets none), and Chain must lead from the issuer to it; all must
// be valid now. An exportable Key is sealed into the store; another Key or a
// Signer stays in this process (see [WithExternalKeys]).
//
// It returns [ErrInvalidDomain], [ErrInvalidCA], [ErrState] as Announce does,
// [ErrSeal], [ErrConflict], or the store's or recorder's error.
func (m *Manager) Adopt(ctx context.Context, domain string, e External) (Generation, error) {
	c, err := m.begin(ctx, domain, true)
	if err != nil {
		return Generation{}, err
	}
	if err := addable(c.doc); err != nil {
		return Generation{}, err
	}
	if (e.Key == nil) == (e.Signer == nil) {
		return Generation{}, fmt.Errorf("%w: want exactly one of Key and Signer", ErrInvalidCA)
	}
	now := m.clock()
	if err := checkExternal(e.Root, e.Chain, now); err != nil {
		return Generation{}, err
	}
	if e.Key != nil && !samePublicKey(e.Key.Public(), e.Chain[0].PublicKey) {
		return Generation{}, fmt.Errorf("%w: key does not match the issuer", ErrInvalidCA)
	}
	g := external(c.doc, e.Root, e.Chain, now)
	// An exportable key is stored; anything else stays with this process.
	if e.Key != nil && exportable(e.Key) {
		if g.IssuerKey, err = m.sealKey(domain, g.Number, roleIssuer, e.Key); err != nil {
			return Generation{}, err
		}
	} else {
		m.mu.Lock()
		m.adopted[adoptedKey{domain, string(e.Chain[0].Raw)}] = signingKey{key: e.Key, signer: e.Signer}
		m.mu.Unlock()
	}
	return m.add(ctx, c, g, "ca.adopt")
}

func exportable(key crypto.Signer) bool {
	_, err := x509.MarshalPKCS8PrivateKey(key)
	return err == nil
}

func external(d *document, root *x509.Certificate, chain []*x509.Certificate, now time.Time) genRecord {
	g := genRecord{Number: d.next(), State: Announced, External: true, Root: slices.Clone(root.Raw), CreatedAt: now}
	for _, c := range chain {
		g.Chain = append(g.Chain, slices.Clone(c.Raw))
	}
	if len(d.Gens) == 0 {
		g.State, g.ActivatedAt = Active, now
	}
	return g
}

// Request makes an issuer key for a domain whose root is somebody else's and
// returns the certificate signing request to give them; [Manager.Install]
// takes the answer. The key is sealed into the store. A second Request
// replaces the first. Only Spec.Name is used; lifetimes and name constraints
// are for whoever signs, so a Spec with name constraints is refused.
//
// It returns [ErrInvalidDomain], [ErrInvalidRequest], [ErrSeal],
// [ErrConflict], or the store's or recorder's error.
func (m *Manager) Request(ctx context.Context, domain string, s Spec) ([]byte, error) {
	c, err := m.begin(ctx, domain, true)
	if err != nil {
		return nil, err
	}
	if len(s.PermittedDNS) > 0 || len(s.ExcludedDNS) > 0 {
		return nil, fmt.Errorf("%w: name constraints are set by whoever signs the request", ErrInvalidRequest)
	}
	key, err := newKey()
	if err != nil {
		return nil, err
	}
	name := s.Name
	if name == "" {
		name = domain
	}
	number := c.doc.next()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: name + " issuer", OrganizationalUnit: []string{"generation " + strconv.FormatInt(number, 10)}},
	}, key)
	if err != nil {
		return nil, fmt.Errorf("ca: request for %q: %w", domain, err)
	}
	// The key is bound to the domain only: which generation it becomes is not
	// fixed until Install.
	sealed, err := m.sealKey(domain, 0, roleRequest, key)
	if err != nil {
		return nil, err
	}
	c.doc.Request = &requestRecord{Key: sealed, CreatedAt: m.clock()}
	if err := m.commit(ctx, c, "ca.request", "", nil); err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// Install takes the certificate somebody else signed for the pending
// [Manager.Request], with their root. chain starts with that certificate.
// The generation is active at once in a domain without generations and
// announced otherwise. The checks are those of [Manager.Adopt].
//
// It returns [ErrUnknownDomain], [ErrNoRequest], [ErrInvalidCA], [ErrState],
// [ErrSeal], [ErrConflict], or the store's or recorder's error.
func (m *Manager) Install(ctx context.Context, domain string, root *x509.Certificate, chain []*x509.Certificate) (Generation, error) {
	c, err := m.begin(ctx, domain, false)
	if err != nil {
		return Generation{}, err
	}
	if c.doc.Request == nil {
		return Generation{}, fmt.Errorf("%w: %q", ErrNoRequest, domain)
	}
	if err := addable(c.doc); err != nil {
		return Generation{}, err
	}
	now := m.clock()
	if err := checkExternal(root, chain, now); err != nil {
		return Generation{}, err
	}
	key, err := m.openKey(domain, 0, roleRequest, c.doc.Request.Key)
	if err != nil {
		return Generation{}, err
	}
	if !samePublicKey(key.Public(), chain[0].PublicKey) {
		return Generation{}, fmt.Errorf("%w: the certificate is not for the pending request", ErrInvalidCA)
	}
	g := external(c.doc, root, chain, now)
	if g.IssuerKey, err = m.sealKey(domain, g.Number, roleIssuer, key); err != nil {
		return Generation{}, err
	}
	c.doc.Request = nil
	return m.add(ctx, c, g, "ca.adopt")
}
