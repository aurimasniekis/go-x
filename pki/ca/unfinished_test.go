package ca_test

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// endings are the ways caller code can leave without returning.
func endings() map[string]func() {
	return map[string]func(){
		"panic":  func() { panic("caller code") },
		"goexit": runtime.Goexit,
	}
}

// trip runs what it was armed with, once.
type trip struct{ f atomic.Pointer[func()] }

func (p *trip) arm(f func()) { p.f.Store(&f) }

func (p *trip) fire() {
	if f := p.f.Swap(nil); f != nil {
		(*f)()
	}
}

// broken is a Store and Sealer that can leave from any of their calls.
type broken struct {
	*ca.Memory

	sealer                          *catest.Sealer
	saved, loading, loaded, opening trip
	loadErr, saveErr                atomic.Bool
}

func (b *broken) Save(ctx context.Context, domain string, doc []byte, have int64) error {
	if err := b.Memory.Save(ctx, domain, doc, have); err != nil {
		return err
	}
	b.saved.fire() // written, as by a database observer
	if b.saveErr.Load() {
		return errDown
	}
	return nil
}

var errDown = errors.New("store down")

func (b *broken) Load(ctx context.Context, domain string) ([]byte, int64, error) {
	if b.loadErr.Load() {
		return nil, 0, errDown
	}
	b.loading.fire()
	doc, version, err := b.Memory.Load(ctx, domain)
	b.loaded.fire()
	return doc, version, err
}

func (b *broken) Seal(aad, plaintext []byte) ([]byte, error) { return b.sealer.Seal(aad, plaintext) }

func (b *broken) Open(aad, sealed []byte) ([]byte, error) {
	b.opening.fire()
	return b.sealer.Open(aad, sealed)
}

func newBroken(t *testing.T, opts ...ca.Option) (*broken, *ca.Manager, *fakeClock) {
	t.Helper()
	b := &broken{Memory: ca.NewMemory(), sealer: catest.NewSealer()}
	clock := newClock()
	m, err := ca.New(b, b, append([]ca.Option{ca.WithClock(clock.Now)}, opts...)...)
	must(t, err)
	return b, m, clock
}

// leave runs f, which must not return.
func leave(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	var returned atomic.Bool
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		f()
		returned.Store(true)
	}()
	<-done
	if returned.Load() {
		t.Fatal("the call returned")
	}
}

// A change that leaves after it was saved must not leave the old state behind.
func TestChangeLeftAfterSave(t *testing.T) {
	t.Parallel()
	points := map[string]func(*broken) *trip{
		"in Save":             func(b *broken) *trip { return &b.saved },
		"reading back":        func(b *broken) *trip { return &b.loading },
		"opening a read back": func(b *broken) *trip { return &b.opening },
	}
	for ending, end := range endings() {
		for point, at := range points {
			t.Run(ending+" "+point, func(t *testing.T) {
				t.Parallel()
				t.Run("Revoke", func(t *testing.T) {
					t.Parallel()
					b, m, _ := newBroken(t)
					g := create(t, m, "d", ca.Spec{})
					announce(t, m, "d") // leaves a key to open in the read back
					certificate(t, m, "d", "a.test")

					at(b).arm(end)
					leave(t, func() { _ = m.Revoke(t.Context(), "d", g.Number, "test") })

					b.loadErr.Store(true)
					_, err := m.Certificate(t.Context(), "d", "a.test")
					wantErr(t, err, errDown)
					b.loadErr.Store(false)
					_, err = m.Certificate(t.Context(), "d", "a.test")
					wantErr(t, err, ca.ErrNoActive)
					_, err = m.Issue(t.Context(), ca.LeafRequest{Domain: "d", DNSNames: []string{"a.test"}})
					wantErr(t, err, ca.ErrNoActive)
				})
				t.Run("Activate", func(t *testing.T) {
					t.Parallel()
					b, m, clock := newBroken(t)
					create(t, m, "d", ca.Spec{})
					next := announce(t, m, "d")
					clock.Advance(time.Minute)
					certificate(t, m, "d", "a.test")

					at(b).arm(end)
					leave(t, func() { _ = m.Activate(t.Context(), "d", next.Number) })

					got := certificate(t, m, "d", "a.test")
					if err := got.Leaf.CheckSignatureFrom(next.Issuer); err != nil {
						t.Errorf("leaf of the old generation: %v", err)
					}
				})
			})
		}
	}
}

// A read that a change overtook must not bring back what the change replaced.
func TestReadOvertakenByLeftSave(t *testing.T) {
	t.Parallel()
	for ending, end := range endings() {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			b, m, _ := newBroken(t)
			g := create(t, m, "d", ca.Spec{})

			read, release, reloaded := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			b.loaded.arm(func() {
				close(read)
				<-release
			})
			go func() { reloaded <- m.Reload(context.WithoutCancel(t.Context()), "d") }()
			<-read
			b.saved.arm(end)
			leave(t, func() { _ = m.Revoke(t.Context(), "d", g.Number, "test") })
			close(release)

			wantErr(t, <-reloaded, ca.ErrConflict)
			_, err := m.Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrNoActive)
		})
	}
}

// A Sealer that leaves while a newer document is read takes the old one along.
func TestReloadLeftBySealer(t *testing.T) {
	t.Parallel()
	for ending, end := range endings() {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			b, m, _ := newBroken(t)
			create(t, m, "d", ca.Spec{})
			other, err := ca.New(b.Memory, b.sealer, ca.WithClock(newClock().Now))
			must(t, err)
			// The announced generation has a key to open; the active one is gone.
			announce(t, other, "d")
			must(t, other.Revoke(t.Context(), "d", 1, "test"))
			certificate(t, m, "d", "a.test")

			b.opening.arm(end)
			leave(t, func() { _ = m.Reload(t.Context(), "d") })

			_, err = m.Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrNoActive)
		})
	}
}

// The clock is read under the Manager's lock, which must not stay held.
func TestClockLeavesStateLookup(t *testing.T) {
	t.Parallel()
	for ending, end := range endings() {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			var now trip
			clock := newClock()
			m, err := ca.New(ca.NewMemory(), catest.NewSealer(), ca.WithClock(func() time.Time {
				now.fire()
				return clock.Now()
			}))
			must(t, err)
			create(t, m, "d", ca.Spec{})

			now.arm(end)
			leave(t, func() { _, _, _ = m.Roots(t.Context(), "d") })

			certificate(t, m, "d", "a.test")
		})
	}
}

// A key that stays in the process must be there if the adoption was saved.
func TestAdoptLeftAfterSave(t *testing.T) {
	t.Parallel()
	for ending, end := range endings() {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			b, m, _ := newBroken(t)
			s := newSigner(t)

			b.saved.arm(end)
			leave(t, func() { adoptSigner(t, m, s, s) })

			certificate(t, m, "d", "a.test")
		})
	}
}

// A recorder that leaves while a failed save is recorded finds the domain
// forgotten already.
func TestRecorderLeavesAfterFailedSave(t *testing.T) {
	t.Parallel()
	for ending, end := range endings() {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			records := audit.SinkFunc(func(_ context.Context, e audit.Event) error {
				if e.Outcome == audit.OutcomeFailure {
					end()
				}
				return nil
			})
			b, m, _ := newBroken(t, ca.WithRecorder(audit.New(records)))
			g := create(t, m, "d", ca.Spec{})

			b.saveErr.Store(true)
			leave(t, func() { _ = m.Revoke(t.Context(), "d", g.Number, "test") })

			_, err := m.Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrNoActive)
		})
	}
}
