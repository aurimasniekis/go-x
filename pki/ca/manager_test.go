package ca_test

import (
	"bytes"
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

func TestTwoManagers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{})
	other := e.manager(t)
	certificate(t, other, "d", "a.test")

	g := announce(t, e.m, "d")
	_, err := other.Announce(t.Context(), "d", ca.Spec{})
	wantErr(t, err, ca.ErrConflict)
	wantErr(t, other.Revoke(t.Context(), "d", 1, ""), ca.ErrConflict)
	_, err = other.RenewIssuer(t.Context(), "d")
	wantErr(t, err, ca.ErrConflict)
	if got := states(t, other, "d"); len(got) != 1 {
		t.Fatalf("states = %v before a reload", got)
	}

	must(t, other.Reload(t.Context(), "d"))
	if got := states(t, other, "d"); !slices.Equal(got, []ca.State{ca.Active, ca.Announced}) {
		t.Fatalf("states = %v after a reload", got)
	}
	e.clock.Advance(time.Minute)
	must(t, other.Activate(t.Context(), "d", g.Number))

	// A revocation reaches the other manager's cache with its reload.
	must(t, e.m.Reload(t.Context(), "d"))
	certificate(t, e.m, "d", "a.test")
	must(t, other.Revoke(t.Context(), "d", g.Number, ""))
	certificate(t, e.m, "d", "a.test")
	must(t, e.m.Reload(t.Context(), "d"))
	_, err = e.m.Certificate(t.Context(), "d", "a.test")
	wantErr(t, err, ca.ErrNoActive)
}

// racing runs before once, ahead of the next Save, and can fail.
type racing struct {
	*ca.Memory

	before     func()
	failLoads  atomic.Bool
	failSave   bool
	failAfter  bool // save, then report a failure
	stale      []byte
	staleAfter int64
}

func (r *racing) Load(ctx context.Context, d string) ([]byte, int64, error) {
	if r.failLoads.Load() {
		return nil, 0, errSink
	}
	if r.stale != nil {
		return r.stale, r.staleAfter, nil
	}
	return r.Memory.Load(ctx, d)
}

func (r *racing) Save(ctx context.Context, d string, doc []byte, have int64) error {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	if r.failSave {
		return errSink
	}
	if err := r.Memory.Save(ctx, d, doc, have); err != nil || !r.failAfter {
		return err
	}
	return errSink
}

// Two managers creating one new domain: one wins.
func TestCreateConflict(t *testing.T) {
	t.Parallel()
	store := &racing{Memory: ca.NewMemory()}
	sealer := catest.NewSealer()
	m, err := ca.New(store, sealer)
	must(t, err)
	other, err := ca.New(store.Memory, sealer)
	must(t, err)
	store.before = func() { create(t, other, "d", ca.Spec{}) }
	_, err = m.Create(t.Context(), "d", ca.Spec{})
	wantErr(t, err, ca.ErrConflict)
}

func TestStoreFailures(t *testing.T) {
	t.Parallel()
	store := &racing{Memory: ca.NewMemory()}
	events := &sink{}
	m, err := ca.New(store, catest.NewSealer(), ca.WithRecorder(audit.New(events)))
	must(t, err)

	store.failSave = true
	_, err = m.Create(t.Context(), "d", ca.Spec{})
	wantErr(t, err, errSink)
	if got := events.actions(); !slices.Equal(got, []string{"ca.create success", "ca.create failure"}) {
		t.Errorf("events = %v", got)
	}
	store.failSave = false

	// Saved but not readable: the manager forgets the domain.
	create(t, m, "d", ca.Spec{})
	certificate(t, m, "d", "a.test")
	store.before = func() { store.failLoads.Store(true) }
	must(t, m.Revoke(t.Context(), "d", 1, ""))
	_, err = m.Certificate(t.Context(), "d", "a.test")
	wantErr(t, err, errSink)
	wantErr(t, m.Reload(t.Context(), "d"), errSink)
	store.failLoads.Store(false)
	_, err = m.Certificate(t.Context(), "d", "a.test")
	wantErr(t, err, ca.ErrNoActive)
}

// A save that reports a failure after writing must not leave the old state in
// use.
func TestSaveFailedAfterWriting(t *testing.T) {
	t.Parallel()
	store := &racing{Memory: ca.NewMemory()}
	m, err := ca.New(store, catest.NewSealer())
	must(t, err)
	create(t, m, "d", ca.Spec{})
	certificate(t, m, "d", "a.test")
	store.failAfter = true
	wantErr(t, m.Revoke(t.Context(), "d", 1, ""), errSink)
	_, err = m.Certificate(t.Context(), "d", "a.test")
	wantErr(t, err, ca.ErrNoActive)
}

// A document this Manager replaced is not taken back, even if a late read
// returns it.
func TestStaleRead(t *testing.T) {
	t.Parallel()
	store := &racing{Memory: ca.NewMemory()}
	m, err := ca.New(store, catest.NewSealer())
	must(t, err)
	create(t, m, "d", ca.Spec{})
	old, version, err := store.Load(t.Context(), "d")
	must(t, err)
	store.before = func() { store.failLoads.Store(true) }
	must(t, m.Revoke(t.Context(), "d", 1, ""))
	store.failLoads.Store(false)
	store.stale, store.staleAfter = old, version
	_, err = m.Certificate(t.Context(), "d", "a.test")
	wantErr(t, err, ca.ErrConflict)
}

// A failed save is followed by a failure event; if that is lost, it counts.
func TestLostFailureEvent(t *testing.T) {
	t.Parallel()
	store := &racing{Memory: ca.NewMemory(), failSave: true}
	events := &sink{}
	m, err := ca.New(store, catest.NewSealer(), ca.WithRecorder(audit.New(events)))
	must(t, err)
	store.before = func() { events.set("*", true) }
	_, err = m.Create(t.Context(), "d", ca.Spec{})
	wantErr(t, err, errSink)
	if m.LostAuditEvents() != 1 {
		t.Errorf("lost = %d", m.LostAuditEvents())
	}
}

func TestAuditStopsLifecycle(t *testing.T) {
	t.Parallel()
	events := &sink{}
	e := newEnv(t, ca.WithRecorder(audit.New(events)), ca.WithRetireCheck(confirm))
	ctx := t.Context()
	s := newSigner(t)

	// refused runs a change with its event failing and checks that the store
	// did not move, then lets it happen.
	refused := func(action, domain string, change func() error) {
		t.Helper()
		before, version, err := e.store.Load(ctx, domain)
		must(t, err)
		events.set(action, true)
		wantErr(t, change(), errSink)
		after, now, err := e.store.Load(ctx, domain)
		must(t, err)
		if now != version || !bytes.Equal(after, before) {
			t.Fatalf("%s: the store changed although it was not recorded", action)
		}
		events.set(action, false)
		must(t, change())
	}

	refused("ca.create", "d", func() error { _, err := e.m.Create(ctx, "d", ca.Spec{}); return err })
	refused("ca.issuer.renew", "d", func() error { _, err := e.m.RenewIssuer(ctx, "d"); return err })
	refused("ca.announce", "d", func() error { _, err := e.m.Announce(ctx, "d", ca.Spec{}); return err })
	e.clock.Advance(time.Minute)
	refused("ca.activate", "d", func() error { return e.m.Activate(ctx, "d", 2) })
	e.clock.Advance(26 * time.Hour)
	refused("ca.retire", "d", func() error { return e.m.Retire(ctx, "d", 1) })
	e.clock.Advance(16 * 24 * time.Hour)
	refused("ca.issuer.renew", "d", func() error { return e.m.Maintain(ctx) })
	refused("ca.revoke", "d", func() error { return e.m.Revoke(ctx, "d", 2, "leak") })
	refused("ca.adopt", "x", func() error { _, err := e.m.Adopt(ctx, "x", s.External()); return err })

	var csr []byte
	refused("ca.request", "r", func() (err error) { csr, err = e.m.Request(ctx, "r", ca.Spec{}); return err })
	root, issuer := signRequest(t, csr, e.clock.Now())
	refused("ca.adopt", "r", func() error { _, err := e.m.Install(ctx, "r", root, chain(issuer)); return err })

	// The events name the domain and carry the reason.
	events.mu.Lock()
	defer events.mu.Unlock()
	i := slices.IndexFunc(events.events, func(ev audit.Event) bool { return ev.Action == "ca.revoke" })
	if ev := events.events[i]; ev.Target.ID != "d" || ev.Reason != "leak" {
		t.Errorf("revoke event = %+v", ev)
	}
}

func TestOptions(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]ca.Option{
		"clock":    ca.WithClock(nil),
		"domain":   ca.WithDomain(nil),
		"leaf":     ca.WithLeafLifetime(time.Second),
		"cache":    ca.WithCacheSize(0),
		"timeout":  ca.WithIssueTimeout(0),
		"announce": ca.WithMinAnnounce(-1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ca.New(ca.NewMemory(), catest.NewSealer(), o)
			wantErr(t, err, ca.ErrInvalidOption)
		})
	}
	_, err := ca.New(nil, catest.NewSealer())
	wantErr(t, err, ca.ErrInvalidOption)
	_, err = ca.New(ca.NewMemory(), nil)
	wantErr(t, err, ca.ErrInvalidOption)
	_, err = ca.New(ca.NewMemory(), catest.NewSealer(), nil)
	must(t, err)
}
