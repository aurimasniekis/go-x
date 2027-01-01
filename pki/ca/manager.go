package ca

import (
	"bytes"
	"container/list"
	"context"
	"crypto"
	"crypto/x509"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audit"
)

// Manager owns the CAs of all trust domains in one [Store]. Create it with
// [New]; the zero Manager is not usable. A Manager is safe for concurrent
// use.
//
// A domain's document is loaded when it is first needed and then kept until
// [Manager.Reload], [Manager.Maintain] or a change through this Manager reads
// it again. A change another Manager made, including a revocation, is not
// seen before that.
//
// Methods that change a domain work on the state the Manager has loaded and
// return [ErrConflict] when the store has moved on.
type Manager struct {
	store  Store
	sealer Sealer

	now           func() time.Time
	rec           *audit.Recorder
	strict        bool
	domainFor     func(string) string
	leafLife      time.Duration
	cacheSize     int
	issueTimeout  time.Duration
	minAnnounce   time.Duration
	activateCheck func(context.Context, string, int64) error
	retireCheck   func(context.Context, string, int64, time.Time) error
	externalKeys  func(context.Context, string, *x509.Certificate) (crypto.Signer, Signer, error)

	lost atomic.Uint64

	mu      sync.Mutex
	domains map[string]*domainState
	adopted map[adoptedKey]signingKey // keys and Signers given to this process
	entries map[leafKey]*list.Element
	recent  *list.List // of *leafEntry, most recently used first
	flights map[flightKey]*flight
	// replaced is the newest version this Manager replaced, by domain.
	replaced map[string]int64
}

// New returns a Manager over store that protects private keys with sealer.
// It does no I/O. It returns [ErrInvalidOption] for a nil store or sealer or
// a bad option.
func New(store Store, sealer Sealer, opts ...Option) (*Manager, error) {
	if store == nil || sealer == nil {
		return nil, fmt.Errorf("%w: nil store or sealer", ErrInvalidOption)
	}
	m := &Manager{
		store:  store,
		sealer: sealer,
		now:    time.Now,
		domainFor: func(tenant string) string {
			if tenant == "" {
				return "default"
			}
			return tenant
		},
		leafLife:     DefaultLeafLifetime,
		cacheSize:    DefaultCacheSize,
		issueTimeout: DefaultIssueTimeout,
		minAnnounce:  DefaultMinAnnounce,
		domains:      map[string]*domainState{},
		adopted:      map[adoptedKey]signingKey{},
		entries:      map[leafKey]*list.Element{},
		recent:       list.New(),
		flights:      map[flightKey]*flight{},
		replaced:     map[string]int64{},
	}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(m); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// LostAuditEvents returns how many audit events could not be recorded and
// did not stop anything: issued certificates without [WithStrictAudit], and
// the failure events that follow a save that failed.
func (m *Manager) LostAuditEvents() uint64 { return m.lost.Load() }

// adoptedKey names an issuer in one domain: domains share no keys.
type adoptedKey struct{ domain, issuer string }

func checkDomain(domain string) error {
	if domain == "" || len(domain) > 100 || !utf8.ValidString(domain) {
		return ErrInvalidDomain
	}
	for _, r := range domain {
		if unicode.IsControl(r) {
			return ErrInvalidDomain
		}
	}
	return nil
}

// state returns the loaded state of a domain, reading it if necessary. It
// returns ErrUnknownDomain if there is none.
func (m *Manager) state(ctx context.Context, domain string) (*domainState, error) {
	if err := checkDomain(domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	st := m.domains[domain]
	m.mu.Unlock()
	if st != nil {
		return st, nil
	}
	return m.load(ctx, domain)
}

// load reads a domain from the store and makes it the loaded state, unless a
// newer one is there already.
func (m *Manager) load(ctx context.Context, domain string) (*domainState, error) {
	raw, version, err := m.store.Load(ctx, domain)
	if err != nil {
		return nil, fmt.Errorf("ca: load %q: %w", domain, err)
	}
	if version == 0 {
		m.evict(domain)
		return nil, fmt.Errorf("%w: %q", ErrUnknownDomain, domain)
	}
	m.mu.Lock()
	old := m.domains[domain]
	m.mu.Unlock()
	if old != nil && old.version == version {
		return old, nil
	}
	st, err := m.parse(domain, raw, version)
	if err != nil {
		// What is stored cannot be used, so what was loaded before must not be.
		m.evict(domain)
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.domains[domain]; cur != nil && cur.version >= version {
		return cur, nil
	}
	if replaced, ok := m.replaced[domain]; ok && version <= replaced {
		return nil, fmt.Errorf("%w: %q: the store returned a replaced document", ErrConflict, domain)
	}
	m.domains[domain] = st
	m.purgeLocked(domain)
	return st, nil
}

func (m *Manager) evict(domain string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.domains, domain)
	m.purgeLocked(domain)
}

// Reload reads the domain from the store again, to pick up what another
// process changed. It returns [ErrUnknownDomain], [ErrSeal], [ErrCorrupt] or
// the store's error; after the first three the Manager no longer holds the
// domain, so it issues nothing for it.
func (m *Manager) Reload(ctx context.Context, domain string) error {
	if err := checkDomain(domain); err != nil {
		return err
	}
	_, err := m.load(ctx, domain)
	return err
}

// Roots returns the roots that clients of the domain have to trust, oldest
// first: those of the announced, active and retiring generations. The
// sequence rises with every saved change, so a distributor can tell whether
// it has to hand the bundle out again. A domain whose generations are all
// revoked or retired has no roots.
func (m *Manager) Roots(ctx context.Context, domain string) ([]*x509.Certificate, uint64, error) {
	st, err := m.state(ctx, domain)
	if err != nil {
		return nil, 0, err
	}
	var roots []*x509.Certificate
	var seen [][]byte
	for i := range st.doc.Gens {
		g := &st.doc.Gens[i]
		if !g.trusted() || slices.ContainsFunc(seen, func(b []byte) bool { return bytes.Equal(b, g.Root) }) {
			continue
		}
		cert, err := x509.ParseCertificate(g.Root)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		seen, roots = append(seen, g.Root), append(roots, cert)
	}
	return roots, st.doc.Sequence, nil
}

// Generations returns every generation of the domain, oldest first,
// including retired and revoked ones.
func (m *Manager) Generations(ctx context.Context, domain string) ([]Generation, error) {
	st, err := m.state(ctx, domain)
	if err != nil {
		return nil, err
	}
	out := make([]Generation, 0, len(st.doc.Gens))
	for i := range st.doc.Gens {
		g, err := publicGeneration(&st.doc.Gens[i])
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}
