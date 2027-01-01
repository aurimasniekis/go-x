package ca_test

import (
	"context"
	"crypto/tls"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// hanging is a signer that can be made to stop answering, and counts the calls
// in progress.
type hanging struct {
	*catest.Signer

	hang    atomic.Bool
	release chan struct{}

	entered, inside, peak atomic.Int64
}

func newHanging(tb testing.TB) *hanging {
	tb.Helper()
	return &hanging{Signer: newSigner(tb), release: make(chan struct{})}
}

func (h *hanging) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
	h.entered.Add(1)
	n := h.inside.Add(1)
	defer h.inside.Add(-1)
	for old := h.peak.Load(); n > old && !h.peak.CompareAndSwap(old, n); old = h.peak.Load() {
	}
	if h.hang.Load() {
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.Signer.Sign(ctx, r)
}

// A signer that hangs does not delay a caller who has a valid leaf.
func TestHangingRenewal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueTimeout(10*time.Second))
		h := newHanging(t)
		adoptSigner(t, e.m, h.Signer, h)
		first := certificate(t, e.m, "d", "a.test")
		h.hang.Store(true)
		e.clock.Advance(13 * time.Hour)

		began := time.Now()
		for range 20 {
			canceled, cancel := context.WithCancel(t.Context())
			cancel() // a caller in no position to wait
			got, err := e.m.Certificate(canceled, "d", "a.test")
			must(t, err)
			if got.Leaf.SerialNumber.Cmp(first.Leaf.SerialNumber) != 0 {
				t.Fatal("another leaf")
			}
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("callers waited %s", waited)
		}
		synctest.Wait()
		if n := h.entered.Load(); n != 2 {
			t.Errorf("%d signer calls, want one renewal", n-1)
		}
		time.Sleep(11 * time.Second) // the issue timeout ends the renewal
		synctest.Wait()
		if h.inside.Load() != 0 {
			t.Error("the renewal is still running")
		}
	})
}

// Issues in progress are bounded, and one nobody waits for is canceled.
func TestIssueLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueLimit(3)) // one of them is for renewals
		h := newHanging(t)
		adoptSigner(t, e.m, h.Signer, h)
		h.hang.Store(true)

		canceled, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		errs := make([]error, 20)
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = e.m.Certificate(canceled, "d", "h"+strconv.Itoa(i)+".test")
			})
		}
		var direct error
		wg.Go(func() {
			_, direct = e.m.Issue(canceled, ca.LeafRequest{Domain: "d", DNSNames: []string{"x.test"}})
		})
		synctest.Wait()
		if n := h.inside.Load(); n != 2 {
			t.Errorf("%d issues in progress, want 2", n)
		}
		cancel()
		wg.Wait()
		synctest.Wait()
		for _, err := range errs {
			wantErr(t, err, context.Canceled)
		}
		wantErr(t, direct, context.Canceled)
		// A queued issue may have taken a freed slot before its own callers
		// left; it is canceled too, and the bound holds.
		if h.inside.Load() != 0 || h.peak.Load() != 2 {
			t.Errorf("%d still signing, at most %d at once", h.inside.Load(), h.peak.Load())
		}

		// The slots are free again, and a waiter gets one when it is.
		h.hang.Store(false)
		certificate(t, e.m, "d", "a.test")
	})
}

// A renewal does not queue for a slot.
func TestRenewalWithoutSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueLimit(1))
		h := newHanging(t)
		adoptSigner(t, e.m, h.Signer, h)
		certificate(t, e.m, "d", "a.test")
		e.clock.Advance(13 * time.Hour)
		h.hang.Store(true)
		var wg sync.WaitGroup
		wg.Go(func() { certificate(t, e.m, "d", "b.test") })
		synctest.Wait()
		certificate(t, e.m, "d", "a.test")
		close(h.release)
		wg.Wait()
		synctest.Wait()
		if n := h.entered.Load(); n != 2 {
			t.Errorf("%d signer calls, want no renewal", n)
		}
	})
}

// Validity is checked again after waiting for an issue.
func TestLeafEndsWhileWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		h := newHanging(t)
		adoptSigner(t, e.m, h.Signer, h)
		h.hang.Store(true)
		var err error
		var wg sync.WaitGroup
		wg.Go(func() { _, err = e.m.Certificate(t.Context(), "d", "a.test") })
		synctest.Wait()
		e.clock.Advance(25 * time.Hour)
		close(h.release)
		wg.Wait()
		wantErr(t, err, ca.ErrExpired)
	})
}

// A process cut off from the store stops signing after the maximum age.
func TestMaxStateAge(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		opts []ca.Option
		age  time.Duration
		ok   bool
	}{
		{"default, within", nil, 24 * time.Hour, true},
		{"default, past", nil, 24*time.Hour + time.Second, false},
		{"clock far back", nil, -25 * time.Hour, false},
		{"shorter", []ca.Option{ca.WithMaxStateAge(time.Minute)}, 2 * time.Minute, false},
		{"off", []ca.Option{ca.WithMaxStateAge(0)}, 20 * 24 * time.Hour, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &racing{Memory: ca.NewMemory()}
			clock := newClock()
			opts := append([]ca.Option{ca.WithClock(clock.Now)}, tt.opts...)
			m, err := ca.New(store, catest.NewSealer(), opts...)
			must(t, err)
			create(t, m, "d", ca.Spec{})
			certificate(t, m, "d", "a.test")
			store.failLoads.Store(true)
			clock.Advance(tt.age)
			_, _, err = m.Roots(t.Context(), "d")
			if tt.ok {
				must(t, err)
				return
			}
			wantErr(t, err, ca.ErrStale)
			wantErr(t, err, errSink)
			_, err = m.Certificate(t.Context(), "d", "new.test")
			wantErr(t, err, ca.ErrStale)
			// It reads again by itself when the store is back.
			store.failLoads.Store(false)
			_, _, err = m.Roots(t.Context(), "d")
			must(t, err)
		})
	}
	t.Run("a successful reload renews the age", func(t *testing.T) {
		t.Parallel()
		store := &racing{Memory: ca.NewMemory()}
		clock := newClock()
		m, err := ca.New(store, catest.NewSealer(), ca.WithClock(clock.Now))
		must(t, err)
		create(t, m, "d", ca.Spec{})
		clock.Advance(20 * time.Hour)
		must(t, m.Reload(t.Context(), "d"))
		store.failLoads.Store(true)
		clock.Advance(20 * time.Hour)
		certificate(t, m, "d", "a.test")
	})
}

// forgetting is a store that lost a domain.
type forgetting struct {
	*ca.Memory

	lost     bool
	failList bool
}

func (f *forgetting) Load(ctx context.Context, d string) ([]byte, int64, error) {
	if f.lost {
		return nil, 0, nil
	}
	return f.Memory.Load(ctx, d)
}

func (f *forgetting) Domains(ctx context.Context) ([]string, error) {
	if f.failList {
		return nil, errSink
	}
	if f.lost {
		return nil, nil
	}
	return f.Memory.Domains(ctx)
}

func TestMaintainVisitsLoadedDomains(t *testing.T) {
	t.Parallel()
	store := &forgetting{Memory: ca.NewMemory()}
	m, err := ca.New(store, catest.NewSealer())
	must(t, err)
	create(t, m, "d", ca.Spec{})
	certificate(t, m, "d", "a.test")
	store.failList = true
	wantErr(t, m.Maintain(t.Context()), errSink)
	store.failList, store.lost = false, true
	wantErr(t, m.Maintain(t.Context()), ca.ErrUnknownDomain)
	_, err = m.Certificate(t.Context(), "d", "a.test")
	wantErr(t, err, ca.ErrUnknownDomain)
	must(t, m.Maintain(t.Context()))
}

// slow takes a second for every signature.
type slow struct{ *catest.Signer }

func (s slow) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.Signer.Sign(ctx, r)
}

// A flood of new names does not keep a known host from being renewed, before
// its leaf ends or after.
func TestRenewalDuringFlood(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueLimit(4))
		s := newSigner(t)
		adoptSigner(t, e.m, s, slow{s})
		first := certificate(t, e.m, "d", "known.test")

		flood, stop := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Go(func() { _, _ = e.m.Certificate(flood, "d", "n"+strconv.Itoa(i)+".test") })
		}
		synctest.Wait()

		e.clock.Advance(13 * time.Hour)
		certificate(t, e.m, "d", "known.test") // starts the renewal
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		second := certificate(t, e.m, "d", "known.test")
		if second.Leaf.SerialNumber.Cmp(first.Leaf.SerialNumber) == 0 {
			t.Error("not renewed during the flood")
		}

		e.clock.Advance(25 * time.Hour)
		began := time.Now()
		certificate(t, e.m, "d", "known.test")
		if waited := time.Since(began); waited > 2*time.Second {
			t.Errorf("waited %s behind new names", waited)
		}
		stop()
		wg.Wait()
	})
}

// A leaf about to end is replaced before it is handed out, if that works.
func TestEndingLeaf(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		s := newSigner(t)
		adoptSigner(t, e.m, s, s)
		first := certificate(t, e.m, "d", "a.test")
		e.clock.Advance(24*time.Hour - 30*time.Second)
		second := certificate(t, e.m, "d", "a.test")
		if second.Leaf.SerialNumber.Cmp(first.Leaf.SerialNumber) == 0 {
			t.Fatal("got a leaf with 30 seconds left")
		}
		e.clock.Advance(24*time.Hour - 30*time.Second)
		s.Err = errSink
		for range 3 {
			if got := certificate(t, e.m, "d", "a.test"); got.Leaf.SerialNumber.Cmp(second.Leaf.SerialNumber) != 0 {
				t.Fatal("expected the cached leaf")
			}
		}
		if s.Calls() != 3 {
			t.Errorf("%d signer calls, want one failed try", s.Calls())
		}
	})
}

// panicking panics instead of signing, until told otherwise.
type panicking struct {
	*catest.Signer

	calm *atomic.Bool
}

func (p panicking) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
	if !p.calm.Load() {
		panic("signer")
	}
	return p.Signer.Sign(ctx, r)
}

// Issue gives its slot back when a Signer panics or hangs.
func TestIssueSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueLimit(1), ca.WithIssueTimeout(time.Second))
		s := newSigner(t)
		p := panicking{s, &atomic.Bool{}}
		adoptSigner(t, e.m, s, p)
		r := ca.LeafRequest{Domain: "d", DNSNames: []string{"a.test"}}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_, _ = e.m.Issue(t.Context(), r)
		}()
		p.calm.Store(true)
		_, err := e.m.Issue(t.Context(), r)
		must(t, err)
	})
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueTimeout(time.Second))
		s := newSigner(t)
		adoptSigner(t, e.m, s, gate{s, make(chan struct{})})
		_, err := e.m.Issue(t.Context(), ca.LeafRequest{Domain: "d", DNSNames: []string{"a.test"}})
		wantErr(t, err, context.DeadlineExceeded)
	})
}

// counted counts the reads of a store and can answer with an old document.
type counted struct {
	*ca.Memory

	loads   atomic.Int64
	old     []byte
	version int64
}

func (c *counted) Load(ctx context.Context, d string) ([]byte, int64, error) {
	c.loads.Add(1)
	if c.old != nil {
		return c.old, c.version, nil
	}
	return c.Memory.Load(ctx, d)
}

// A store put back to an older version is not read on every call.
func TestStorePutBack(t *testing.T) {
	t.Parallel()
	store, sealer, clock := &counted{Memory: ca.NewMemory()}, catest.NewSealer(), newClock()
	m, err := ca.New(store, sealer, ca.WithClock(clock.Now))
	must(t, err)
	create(t, m, "d", ca.Spec{})
	old, version, err := store.Memory.Load(t.Context(), "d")
	must(t, err)
	announce(t, m, "d")
	store.old, store.version = old, version
	clock.Advance(25 * time.Hour)
	before := store.loads.Load()
	for range 100 {
		certificate(t, m, "d", "a.test")
	}
	if n := store.loads.Load() - before; n != 1 {
		t.Errorf("%d reads, want 1", n)
	}
	if got := states(t, m, "d"); len(got) != 2 {
		t.Errorf("states = %v: went back to the old document", got)
	}
}

// exiting ends the calling goroutine instead of signing, as t.FailNow does,
// until told otherwise.
type exiting struct {
	*catest.Signer

	calm *atomic.Bool
}

func (x exiting) Sign(ctx context.Context, r ca.LeafRequest) ([][]byte, error) {
	if !x.calm.Load() {
		runtime.Goexit()
	}
	return x.Signer.Sign(ctx, r)
}

// A Signer that ends its goroutine costs neither the slot nor the host.
func TestSignerGoexit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueLimit(1))
		s := newSigner(t)
		x := exiting{s, &atomic.Bool{}}
		adoptSigner(t, e.m, s, x)
		_, err := e.m.Certificate(t.Context(), "d", "a.test")
		wantErr(t, err, ca.ErrSigner)
		x.calm.Store(true)
		certificate(t, e.m, "d", "a.test")
	})
}

// Revoking a generation while a caller waits to replace its ending leaf does
// not give the caller that leaf when the issue then fails.
func TestRevokeWhileReplacingEndingLeaf(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		h := newHanging(t)
		adoptSigner(t, e.m, h.Signer, h)
		certificate(t, e.m, "d", "a.test")
		e.clock.Advance(24*time.Hour - 30*time.Second)
		h.hang.Store(true)

		var cert *tls.Certificate
		var err error
		var wg sync.WaitGroup
		wg.Go(func() { cert, err = e.m.Certificate(t.Context(), "d", "a.test") })
		synctest.Wait()
		must(t, e.m.Revoke(t.Context(), "d", 1, ""))
		h.Err = errSink
		close(h.release)
		wg.Wait()
		wantErr(t, err, ca.ErrSigner)
		if cert != nil {
			t.Error("got a leaf of a revoked generation")
		}
	})
}

// When the reserved slot is taken, a renewal uses a general one.
func TestRenewalUsesGeneralSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, ca.WithIssueLimit(2)) // one of them is for renewals
		h := newHanging(t)
		adoptSigner(t, e.m, h.Signer, h)
		certificate(t, e.m, "d", "a.test")
		certificate(t, e.m, "d", "b.test")
		e.clock.Advance(13 * time.Hour)
		h.hang.Store(true)
		certificate(t, e.m, "d", "a.test")
		certificate(t, e.m, "d", "b.test")
		synctest.Wait()
		if n := h.inside.Load(); n != 2 {
			t.Errorf("%d renewals in progress, want 2", n)
		}
		close(h.release)
		synctest.Wait()
	})
}
