package ca_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

var start = time.Date(2030, 3, 1, 12, 0, 0, 0, time.UTC)

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock { return &fakeClock{now: start} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// env is a Manager with everything under the test's control.
type env struct {
	m      *ca.Manager
	store  *ca.Memory
	sealer *catest.Sealer
	clock  *fakeClock
}

func newEnv(tb testing.TB, opts ...ca.Option) env {
	tb.Helper()
	e := env{store: ca.NewMemory(), sealer: catest.NewSealer(), clock: newClock()}
	e.m = e.manager(tb, opts...)
	return e
}

// manager returns another Manager on the same store, sealer and clock.
func (e env) manager(tb testing.TB, opts ...ca.Option) *ca.Manager {
	tb.Helper()
	all := append([]ca.Option{ca.WithClock(e.clock.Now)}, opts...)
	m, err := ca.New(e.store, e.sealer, all...)
	must(tb, err)
	return m
}

func must(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func wantErr(tb testing.TB, got, want error) {
	tb.Helper()
	if !errors.Is(got, want) {
		tb.Fatalf("error = %v, want %v", got, want)
	}
}

func create(tb testing.TB, m *ca.Manager, domain string, s ca.Spec) ca.Generation {
	tb.Helper()
	g, err := m.Create(tb.Context(), domain, s)
	must(tb, err)
	return g
}

func announce(tb testing.TB, m *ca.Manager, domain string) ca.Generation {
	tb.Helper()
	g, err := m.Announce(tb.Context(), domain, ca.Spec{})
	must(tb, err)
	return g
}

// rotate announces and activates a new generation.
func rotate(tb testing.TB, e env, domain string) ca.Generation {
	tb.Helper()
	g := announce(tb, e.m, domain)
	e.clock.Advance(time.Minute)
	must(tb, e.m.Activate(tb.Context(), domain, g.Number))
	return g
}

func newSigner(tb testing.TB) *catest.Signer {
	tb.Helper()
	s, err := catest.NewSigner(start)
	must(tb, err)
	return s
}

// adoptSigner adopts s as the CA of domain "d", signed through signer.
func adoptSigner(tb testing.TB, m *ca.Manager, s *catest.Signer, signer ca.Signer) {
	tb.Helper()
	_, err := m.Adopt(tb.Context(), "d", ca.External{Root: s.Root, Chain: chain(s.Issuer), Signer: signer})
	must(tb, err)
}

func chain(certs ...*x509.Certificate) []*x509.Certificate { return certs }

func certificate(tb testing.TB, m *ca.Manager, domain, host string) *tls.Certificate {
	tb.Helper()
	c, err := m.Certificate(tb.Context(), domain, host)
	must(tb, err)
	return c
}

func states(tb testing.TB, m *ca.Manager, domain string) []ca.State {
	tb.Helper()
	gens, err := m.Generations(tb.Context(), domain)
	must(tb, err)
	out := make([]ca.State, len(gens))
	for i := range gens {
		out[i] = gens[i].State
	}
	return out
}

// verify checks a leaf as a client with one trusted root would, with the
// certificates the server sends.
func verify(cert *tls.Certificate, root *x509.Certificate, send [][]byte, host string, now time.Time) error {
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(root)
	for _, der := range send {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		inter.AddCert(c)
	}
	_, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: now, DNSName: host})
	return err
}

// editDocument changes the stored document of a domain behind the Manager.
func editDocument(tb testing.TB, s ca.Store, domain string, edit func(doc map[string]any)) {
	tb.Helper()
	raw, version, err := s.Load(tb.Context(), domain)
	must(tb, err)
	var doc map[string]any
	must(tb, json.Unmarshal(raw, &doc))
	edit(doc)
	raw, err = json.Marshal(doc)
	must(tb, err)
	must(tb, s.Save(tb.Context(), domain, raw, version))
}

func genDoc(doc map[string]any, i int) map[string]any {
	gens, _ := doc["generations"].([]any)
	g, _ := gens[i].(map[string]any)
	return g
}

var errSink = errors.New("sink down")

// sink records events and fails for the actions in fail ("*": all).
type sink struct {
	mu     sync.Mutex
	fail   map[string]bool
	events []audit.Event
}

func (s *sink) Write(_ context.Context, e audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail[e.Action] || s.fail["*"] {
		return errSink
	}
	s.events = append(s.events, e)
	return nil
}

func (s *sink) set(action string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail == nil {
		s.fail = map[string]bool{}
	}
	s.fail[action] = fail
}

func (s *sink) actions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i := range s.events {
		out = append(out, s.events[i].Action+" "+string(s.events[i].Outcome))
	}
	return out
}
