package ca

import (
	"bytes"
	"container/list"
	"context"
	"crypto"
	"crypto/x509"
	"fmt"
	"maps"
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
// it again, or until it is older than the maximum age (see
// [WithMaxStateAge]). A change another Manager made, including a revocation,
// is not seen before one of these succeeds.
//
// Methods that change a domain work on the state the Manager has loaded and
// return [ErrConflict] when the store has moved on.
//
// If a save does not finish, by an error other than ErrConflict, a panic or a
// runtime.Goexit, the Manager forgets the domain: the next use reads the store
// or fails. A read that was on its way then returns ErrConflict.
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
	maxAge        time.Duration
	// An issue in progress holds a place in one of these; only renewals may
	// use reserved.
	slots    chan struct{}
	reserved chan struct{}

	lost atomic.Uint64

	mu      sync.Mutex
	domains map[string]*domainState
	adopted map[adoptedKey]*signingKey // keys and Signers given to this process
	entries map[leafKey]*list.Element
	recent  *list.List // of *leafEntry, most recently used first
	flights map[flightKey]*flight
	// replaced is the newest version this Manager replaced, by domain.
	replaced map[string]int64
	// distrusted counts, by domain, the saves that may or may not have written:
	// a read that one of them overtook must not become the loaded state.
	distrusted map[string]uint64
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
		maxAge:       DefaultMaxStateAge,
		domains:      map[string]*domainState{},
		adopted:      map[adoptedKey]*signingKey{},
		entries:      map[leafKey]*list.Element{},
		recent:       list.New(),
		flights:      map[flightKey]*flight{},
		replaced:     map[string]int64{},
		distrusted:   map[string]uint64{},
	}
	m.limit(DefaultIssueLimit)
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

// limit splits n issue slots: a quarter, at least one if there are two, is
// kept for hosts that have a leaf already.
func (m *Manager) limit(n int) {
	reserved := n / 4
	if n >= 2 {
		reserved = max(reserved, 1)
	}
	m.slots, m.reserved = make(chan struct{}, n-reserved), make(chan struct{}, reserved)
}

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

// state returns the loaded state of a domain, reading it if necessary or if it
// is too old. It returns ErrUnknownDomain if there is none.
func (m *Manager) state(ctx context.Context, domain string) (*domainState, error) {
	if err := checkDomain(domain); err != nil {
		return nil, err
	}
	st, old := m.lookup(domain)
	if st != nil && !old {
		return st, nil
	}
	st, err := m.load(ctx, domain)
	if err != nil && old {
		return nil, fmt.Errorf("%w: %q: %w", ErrStale, domain, err)
	}
	return st, err
}

// lookup returns the loaded state of a domain, if any, and whether it is too
// old.
func (m *Manager) lookup(domain string) (st *domainState, old bool) {
	m.mu.Lock()
	// The clock is the caller's: it may panic.
	defer m.mu.Unlock()
	st = m.domains[domain]
	// A clock that went far back says as little about the age as one that
	// went forward.
	return st, st != nil && m.maxAge > 0 && m.now().Sub(st.loadedAt).Abs() > m.maxAge
}

// load reads a domain from the store and makes it the loaded state, unless a
// newer one is there already.
func (m *Manager) load(ctx context.Context, domain string) (*domainState, error) {
	asked := m.now()
	m.mu.Lock()
	distrusted := m.distrusted[domain]
	m.mu.Unlock()
	raw, version, err := m.store.Load(ctx, domain)
	if err != nil {
		return nil, fmt.Errorf("ca: load %q: %w", domain, err)
	}
	if version == 0 {
		m.evict(domain)
		return nil, fmt.Errorf("%w: %q", ErrUnknownDomain, domain)
	}
	m.mu.Lock()
	if old := m.domains[domain]; old != nil && old.version == version {
		old.loadedAt = asked
		m.mu.Unlock()
		return old, nil
	}
	m.mu.Unlock()
	st, err := m.parseOrEvict(domain, raw, version)
	if err != nil {
		return nil, err
	}
	st.loadedAt = asked
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.domains[domain]; cur != nil && cur.version >= version {
		// A store put back to an older version: what was loaded stays, and
		// the store is not asked again on every call.
		cur.loadedAt = later(cur.loadedAt, asked)
		return cur, nil
	}
	if replaced, ok := m.replaced[domain]; ok && version <= replaced {
		return nil, fmt.Errorf("%w: %q: the store returned a replaced document", ErrConflict, domain)
	}
	if m.distrusted[domain] != distrusted {
		return nil, fmt.Errorf("%w: %q: a save of unknown outcome overtook the read", ErrConflict, domain)
	}
	m.domains[domain] = st
	m.purgeLocked(domain)
	return st, nil
}

// parseOrEvict is parse that forgets the domain unless it succeeds: what is
// stored cannot be used, so what was loaded before must not be. The Sealer may
// also panic or end the goroutine.
func (m *Manager) parseOrEvict(domain string, raw []byte, version int64) (st *domainState, err error) {
	parsed := false
	defer func() {
		if !parsed {
			m.evict(domain)
		}
	}()
	st, err = m.parse(domain, raw, version)
	parsed = err == nil
	return st, err
}

// distrust forgets a domain after a save that may or may not have written,
// along with every read of it that is on its way.
func (m *Manager) distrust(domain string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.distrusted[domain]++
	delete(m.domains, domain)
	m.purgeLocked(domain)
}

func (m *Manager) evict(domain string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.domains, domain)
	m.purgeLocked(domain)
}

// loaded returns the domains that are in memory.
func (m *Manager) loaded() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Keys(m.domains))
}

// Reload reads the domain from the store again, to pick up what another
// process changed. It returns [ErrUnknownDomain], [ErrSeal], [ErrCorrupt],
// [ErrConflict] if the read was overtaken by a change of this Manager, or the
// store's error; after the first three the Manager no longer holds the domain,
// so it issues nothing for it. Neither does it after a Sealer that panicked or
// ended the goroutine while the domain was read.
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
