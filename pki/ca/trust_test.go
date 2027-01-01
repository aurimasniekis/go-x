package ca_test

import (
	"crypto/x509"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

func wantStillTrusted(t *testing.T, err error, through int64, shared bool) {
	t.Helper()
	still, ok := errors.AsType[*ca.StillTrustedError](err)
	if !ok || still.Through != through || still.SharedRoot != shared {
		t.Fatalf("error = %v, want still trusted through %d, shared %v", err, through, shared)
	}
}

// crossing is an old and a new external root with the cross certificates
// between them, and one intermediate that both certify.
type crossing struct {
	old, next, oldByNext, nextByOld, middle, middleByNext testCA
}

func newCrossing(t *testing.T) crossing {
	t.Helper()
	var c crossing
	c.old = makeCA(t, "old root", 3, nil, nil)
	c.next = makeCA(t, "next root", 3, nil, nil)
	c.oldByNext = makeCA(t, "old root", 2, &c.next, c.old.key)
	c.nextByOld = makeCA(t, "next root", 2, &c.old, c.next.key)
	c.middle = makeCA(t, "intermediate", 1, &c.old, nil)
	c.middleByNext = makeCA(t, "intermediate", 1, &c.next, c.middle.key)
	return c
}

// under makes an issuer below parent, adopted with root and the certificates
// between them.
func under(t *testing.T, root, parent testCA, above ...*x509.Certificate) ca.External {
	t.Helper()
	issuer := makeCA(t, "issuer", 0, &parent, nil)
	return ca.External{Root: root.cert, Chain: append(chain(issuer.cert), above...), Key: issuer.key}
}

// adoptBoth adopts first and second and activates the second.
func adoptBoth(t *testing.T, e env, first, second ca.External) {
	t.Helper()
	_, err := e.m.Adopt(t.Context(), "d", first)
	must(t, err)
	_, err = e.m.Adopt(t.Context(), "d", second)
	must(t, err)
	e.clock.Advance(time.Minute)
	must(t, e.m.Activate(t.Context(), "d", 2))
}

func TestRevokeSeesExternalCrossCertificates(t *testing.T) {
	t.Parallel()
	t.Run("the new root certifies the old one", func(t *testing.T) {
		t.Parallel()
		c := newCrossing(t)
		e := newEnv(t)
		adoptBoth(t, e, under(t, c.old, c.old), under(t, c.next, c.old, c.oldByNext.cert))
		wantStillTrusted(t, e.m.Revoke(t.Context(), "d", 1, ""), 2, true)
		wantStillTrusted(t, e.m.Maintain(t.Context()), 2, true)
	})
	t.Run("the old root certifies the new one", func(t *testing.T) {
		t.Parallel()
		c := newCrossing(t)
		e := newEnv(t)
		adoptBoth(t, e, under(t, c.old, c.old), under(t, c.old, c.next, c.nextByOld.cert))
		wantStillTrusted(t, e.m.Revoke(t.Context(), "d", 2, ""), 1, true)
		// The old root is the bundle's own, not a revoked key; the key of the
		// new one, which the revoked chain certified, is.
		_, err := e.m.Adopt(t.Context(), "d", under(t, c.old, c.next, c.nextByOld.cert))
		wantErr(t, err, ca.ErrRevoked)
		_, err = e.m.Adopt(t.Context(), "d", under(t, c.old, c.old))
		must(t, err)
	})
	// An issuer of the old root that the new root's chain sends the cross
	// certificate for is accepted through the old root too.
	t.Run("the cross certificate chain is the revoked one", func(t *testing.T) {
		t.Parallel()
		c := newCrossing(t)
		e := newEnv(t)
		adoptBoth(t, e, under(t, c.old, c.old), under(t, c.next, c.old, c.oldByNext.cert))
		wantStillTrusted(t, e.m.Revoke(t.Context(), "d", 2, ""), 1, true)
	})
	t.Run("one intermediate, two roots, both adopted", func(t *testing.T) {
		t.Parallel()
		c := newCrossing(t)
		e := newEnv(t)
		adoptBoth(t, e, under(t, c.old, c.middle, c.middle.cert), under(t, c.next, c.middle, c.middleByNext.cert))
		wantStillTrusted(t, e.m.Revoke(t.Context(), "d", 1, ""), 2, true)
	})
	t.Run("one intermediate, adopted after the revocation", func(t *testing.T) {
		t.Parallel()
		c := newCrossing(t)
		e := newEnv(t)
		_, err := e.m.Adopt(t.Context(), "d", under(t, c.old, c.middle, c.middle.cert))
		must(t, err)
		must(t, e.m.Revoke(t.Context(), "d", 1, ""))
		for _, ext := range []ca.External{
			under(t, c.next, c.middle, c.middleByNext.cert),
			under(t, c.old, c.middle, c.middle.cert),
			under(t, c.old, c.old),
			under(t, c.next, c.old, c.oldByNext.cert),
		} {
			_, err := e.m.Adopt(t.Context(), "d", ext)
			wantErr(t, err, ca.ErrRevoked)
		}
		_, err = e.m.Adopt(t.Context(), "d", under(t, c.next, c.next))
		must(t, err)
	})
	// A certificate the Manager saw once is a way to the revoked key for good,
	// whether the chain being adopted has it or not.
	t.Run("through a retired cross certificate", func(t *testing.T) {
		t.Parallel()
		c := newCrossing(t)
		e := newEnv(t)
		adoptBoth(t, e, under(t, c.next, c.old, c.oldByNext.cert), under(t, c.old, c.old))
		e.clock.Advance(26 * time.Hour)
		must(t, e.m.Retire(t.Context(), "d", 1))
		must(t, e.m.Revoke(t.Context(), "d", 2, ""))
		_, err := e.m.Adopt(t.Context(), "d", under(t, c.next, c.next))
		wantErr(t, err, ca.ErrRevoked)
		if err == nil || !strings.Contains(err.Error(), "trusted again") {
			t.Errorf("error = %v", err)
		}
	})
}

// A retry after a save that looked failed, or by another process, says what is
// true now.
func TestRevokeAgain(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, events *sink) (*racing, *ca.Manager, *fakeClock) {
		t.Helper()
		store, clock := &racing{Memory: ca.NewMemory()}, newClock()
		m, err := ca.New(store, catest.NewSealer(), ca.WithClock(clock.Now),
			ca.WithRetireCheck(confirm), ca.WithRecorder(audit.New(events)))
		must(t, err)
		create(t, m, "d", ca.Spec{})
		return store, m, clock
	}
	t.Run("still trusted", func(t *testing.T) {
		t.Parallel()
		store, m, clock := setup(t, &sink{})
		announce(t, m, "d")
		store.failAfter = true
		wantErr(t, m.Revoke(t.Context(), "d", 2, ""), errSink)
		store.failAfter = false

		report, err := m.RevokeReport(t.Context(), "d", 2, "")
		wantStillTrusted(t, err, 1, false)
		if report.Generation != 2 || !report.Already || len(report.Also) != 0 {
			t.Errorf("report = %+v", report)
		}
		wantStillTrusted(t, m.Maintain(t.Context()), 1, false)

		// Maintain is quiet once the root that accepts the keys is gone.
		next := announce(t, m, "d")
		clock.Advance(time.Minute)
		must(t, m.Activate(t.Context(), "d", next.Number))
		wantStillTrusted(t, m.Maintain(t.Context()), 1, false)
		clock.Advance(26 * time.Hour)
		must(t, m.Maintain(t.Context()))
		wantErr(t, m.Revoke(t.Context(), "d", 2, ""), ca.ErrState)
	})
	t.Run("older ones went with it", func(t *testing.T) {
		t.Parallel()
		store, m, clock := setup(t, &sink{})
		next := announce(t, m, "d")
		clock.Advance(time.Minute)
		must(t, m.Activate(t.Context(), "d", next.Number))
		store.failAfter = true
		report, err := m.RevokeReport(t.Context(), "d", 2, "")
		wantErr(t, err, errSink)
		if report.Generation != 0 {
			t.Errorf("report of a failed save = %+v", report)
		}
		store.failAfter = false

		report, err = m.RevokeReport(t.Context(), "d", 2, "")
		wantErr(t, err, ca.ErrState)
		if !report.Already || !slices.Equal(report.Also, []int64{1}) {
			t.Errorf("report = %+v", report)
		}
	})
	t.Run("first call", func(t *testing.T) {
		t.Parallel()
		_, m, clock := setup(t, &sink{})
		next := announce(t, m, "d")
		clock.Advance(time.Minute)
		must(t, m.Activate(t.Context(), "d", next.Number))
		report, err := m.RevokeReport(t.Context(), "d", 2, "")
		must(t, err)
		if report.Already || !slices.Equal(report.Also, []int64{1}) {
			t.Errorf("report = %+v", report)
		}
	})
}

func TestRevokeRetired(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := newCrossing(t)
	adoptBoth(t, e, under(t, c.old, c.old), under(t, c.old, c.old))
	e.clock.Advance(26 * time.Hour)
	must(t, e.m.Retire(t.Context(), "d", 1))
	wantErr(t, e.m.Revoke(t.Context(), "d", 1, ""), ca.ErrState)
}

// A request made before a revocation cannot be installed after it: its key may
// be on the machine that was lost.
func TestRevokeDropsRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{})
	csr, err := e.m.Request(t.Context(), "d", ca.Spec{})
	must(t, err)
	must(t, e.m.Revoke(t.Context(), "d", 1, ""))
	root, issuer := signRequest(t, csr, start)
	_, err = e.m.Install(t.Context(), "d", root, chain(issuer))
	wantErr(t, err, ca.ErrNoRequest)
}

// A repeated Revoke reads the store again and names every generation that
// accepts the keys now.
func TestRevokeAgainThroughAll(t *testing.T) {
	t.Parallel()
	root := makeCA(t, "shared root", 2, nil, nil)
	e := newEnv(t)
	other := e.manager(t)
	for _, name := range []string{"one", "two"} {
		ext, _ := issuerUnder(t, root, name)
		_, err := e.m.Adopt(t.Context(), "d", ext)
		must(t, err)
	}
	wantStillTrusted(t, e.m.Revoke(t.Context(), "d", 1, ""), 2, true)

	e.clock.Advance(time.Minute)
	must(t, other.Activate(t.Context(), "d", 2))
	three, _ := issuerUnder(t, root, "three")
	_, err := other.Adopt(t.Context(), "d", three)
	must(t, err)

	err = e.m.Revoke(t.Context(), "d", 1, "")
	still, ok := errors.AsType[*ca.StillTrustedError](err)
	if !ok || still.Through != 2 || !slices.Equal(still.ThroughAll, []int64{2, 3}) {
		t.Fatalf("error = %v, want still trusted through 2 and 3", err)
	}
}

// A certificate that has ended leads nowhere.
func TestEndedCertificateIsNoPath(t *testing.T) {
	t.Parallel()
	root := makeCA(t, "shared root", 2, nil, nil)
	for _, tt := range []struct {
		name    string
		advance time.Duration
		trusted bool
	}{
		{"valid", time.Minute, true},
		{"ended", 2 * time.Hour, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			short := customCA(t, root, func(c *x509.Certificate) { c.NotAfter = start.Add(time.Hour) })
			long, _ := issuerUnder(t, root, "long")
			e := newEnv(t)
			_, err := e.m.Adopt(t.Context(), "d", ca.External{Root: root.cert, Chain: chain(short.cert), Key: short.key})
			must(t, err)
			_, err = e.m.Adopt(t.Context(), "d", long)
			must(t, err)
			e.clock.Advance(tt.advance)
			err = e.m.Revoke(t.Context(), "d", 1, "")
			if tt.trusted {
				wantStillTrusted(t, err, 2, true)
				return
			}
			must(t, err)
		})
	}
}
