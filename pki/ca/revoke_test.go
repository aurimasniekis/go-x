package ca_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// thief is a Sealer that keeps every private key the CA stores, as somebody
// who stole them would.
type thief struct {
	*catest.Sealer

	mu   sync.Mutex
	keys []crypto.Signer
}

func (s *thief) Seal(aad, plaintext []byte) ([]byte, error) {
	if key, err := x509.ParsePKCS8PrivateKey(plaintext); err == nil {
		if signer, ok := key.(crypto.Signer); ok {
			s.take(signer)
		}
	}
	return s.Sealer.Seal(aad, plaintext)
}

func (s *thief) take(key crypto.Signer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, key)
}

// keyOf returns the stolen private key of a certificate.
func (s *thief) keyOf(c *x509.Certificate) crypto.Signer {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.keys {
		if pub, ok := k.Public().(*ecdsa.PublicKey); ok && pub.Equal(c.PublicKey) {
			return k
		}
	}
	return nil
}

// loot is everything a thief has seen: the keys and every certificate that was
// ever part of a chain.
type loot struct {
	*thief

	certs map[string]*x509.Certificate
}

func newLoot() *loot {
	return &loot{thief: &thief{Sealer: catest.NewSealer()}, certs: map[string]*x509.Certificate{}}
}

func (l *loot) see(certs ...*x509.Certificate) {
	for _, c := range certs {
		l.certs[string(c.Raw)] = c
	}
}

// accepted forges a server certificate with the key of parent and returns the
// roots of the bundle under which a client would accept it.
func (l *loot) accepted(t *testing.T, parent *x509.Certificate, roots []*x509.Certificate, now time.Time) []*x509.Certificate {
	t.Helper()
	key := l.keyOf(parent)
	if key == nil {
		return nil
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), DNSNames: []string{"forged.test"},
	}, parent, leafKey.Public(), key)
	must(t, err)
	leaf, err := x509.ParseCertificate(der)
	must(t, err)
	inter, trusted := x509.NewCertPool(), x509.NewCertPool()
	for _, c := range l.certs {
		inter.AddCert(c)
	}
	inter.AddCert(parent)
	for _, r := range roots {
		trusted.AddCert(r)
	}
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: trusted, Intermediates: inter, CurrentTime: now})
	if err != nil {
		return nil
	}
	var out []*x509.Certificate
	for _, c := range chains {
		out = append(out, c[len(c)-1])
	}
	return out
}

// The reviewer's case: the new generation leaks while the old one is still
// retiring, and the old one had signed a cross certificate for it.
func TestRevokeRemovesTheCrossSigner(t *testing.T) {
	t.Parallel()
	events := &sink{}
	l := newLoot()
	clock := newClock()
	m, err := ca.New(ca.NewMemory(), l, ca.WithClock(clock.Now), ca.WithRecorder(audit.New(events)))
	must(t, err)
	first := create(t, m, "d", ca.Spec{})
	second := announce(t, m, "d")
	clock.Advance(time.Minute)
	must(t, m.Activate(t.Context(), "d", 2))
	l.see(first.Chain...)
	l.see(second.Chain...)
	roots, _, err := m.Roots(t.Context(), "d")
	must(t, err)
	if len(l.accepted(t, second.Issuer, roots, clock.Now())) == 0 {
		t.Fatal("the forged certificate should verify before the revocation")
	}

	must(t, m.Revoke(t.Context(), "d", 2, "leak"))
	if got := states(t, m, "d"); !slices.Equal(got, []ca.State{ca.Revoked, ca.Revoked}) {
		t.Errorf("states = %v", got)
	}
	roots, _, err = m.Roots(t.Context(), "d")
	must(t, err)
	if len(roots) != 0 {
		t.Errorf("%d roots left", len(roots))
	}
	gens, err := m.Generations(t.Context(), "d")
	must(t, err)
	if len(gens[1].Chain) != 1 {
		t.Error("the revoked cross certificate is still handed out")
	}
	events.mu.Lock()
	defer events.mu.Unlock()
	last := events.events[len(events.events)-1]
	if got := fmt.Sprint(last.Details["revoked"]); got != "[2 1]" {
		t.Errorf("audit revoked = %s", got)
	}
}

func TestRevokeReportsTheActiveCrossSigner(t *testing.T) {
	t.Parallel()
	events := &sink{}
	e := newEnv(t, ca.WithRecorder(audit.New(events)))
	create(t, e.m, "d", ca.Spec{})
	announce(t, e.m, "d")
	var still *ca.StillTrustedError
	if err := e.m.Revoke(t.Context(), "d", 2, ""); !errors.As(err, &still) || still.Through != 1 {
		t.Fatalf("Revoke = %v", err)
	}
	if got := states(t, e.m, "d"); !slices.Equal(got, []ca.State{ca.Active, ca.Revoked}) {
		t.Errorf("states = %v", got)
	}
	gens, err := e.m.Generations(t.Context(), "d")
	must(t, err)
	if len(gens[1].Chain) != 1 {
		t.Error("the revoked generation still hands out its cross certificate")
	}
	events.mu.Lock()
	defer events.mu.Unlock()
	d := events.events[len(events.events)-1].Details
	if fmt.Sprint(d["generation"], d["trusted_through"]) != "2 1" {
		t.Errorf("audit details = %v", d)
	}
}

// issuerUnder makes another issuer below the same external root.
func issuerUnder(t *testing.T, root testCA, name string) (ca.External, testCA) {
	t.Helper()
	issuer := makeCA(t, name, 1, &root, nil)
	return ca.External{Root: root.cert, Chain: chain(issuer.cert), Key: issuer.key}, issuer
}

// A leaked issuer below a shared external root stays trusted, is reported, and
// cannot come back.
func TestRevokedExternalIssuer(t *testing.T) {
	t.Parallel()
	root := makeCA(t, "offline root", 2, nil, nil)
	one, _ := issuerUnder(t, root, "one")
	two, _ := issuerUnder(t, root, "two")

	t.Run("shared root", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, err := e.m.Adopt(t.Context(), "d", one)
		must(t, err)
		// The same issuer key again is refused while it is in the bundle.
		_, err = e.m.Adopt(t.Context(), "d", one)
		wantErr(t, err, ca.ErrInvalidCA)
		_, err = e.m.Adopt(t.Context(), "d", two)
		must(t, err)
		e.clock.Advance(time.Minute)
		must(t, e.m.Activate(t.Context(), "d", 2))
		var still *ca.StillTrustedError
		if err := e.m.Revoke(t.Context(), "d", 1, ""); !errors.As(err, &still) || !still.SharedRoot || still.Through != 2 {
			t.Fatalf("Revoke = %v", err)
		}
		_, err = e.m.Adopt(t.Context(), "d", one)
		wantErr(t, err, ca.ErrRevoked)
		// Nor as a part of a longer chain.
		oneKey, ok := one.Key.(*ecdsa.PrivateKey)
		if !ok {
			t.Fatal("not an ECDSA key")
		}
		under := makeCA(t, "under one", 0, &testCA{one.Chain[0], oneKey}, nil)
		_, err = e.m.Adopt(t.Context(), "d", ca.External{
			Root: root.cert, Chain: chain(under.cert, one.Chain[0]), Key: under.key,
		})
		wantErr(t, err, ca.ErrRevoked)
		// Another issuer under the shared root is fine.
		three, _ := issuerUnder(t, root, "three")
		_, err = e.m.Adopt(t.Context(), "d", three)
		must(t, err)
	})
	t.Run("only root", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, err := e.m.Adopt(t.Context(), "d", one)
		must(t, err)
		must(t, e.m.Revoke(t.Context(), "d", 1, ""))
		for _, ext := range []ca.External{one, two} {
			_, err := e.m.Adopt(t.Context(), "d", ext)
			wantErr(t, err, ca.ErrRevoked)
		}
		// A new root, and a new issuer, are accepted.
		_, err = e.m.Adopt(t.Context(), "d", newSigner(t).External())
		must(t, err)
	})
	t.Run("install", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		csr, err := e.m.Request(t.Context(), "d", ca.Spec{})
		must(t, err)
		r, issuer := signRequest(t, csr, start)
		_, err = e.m.Install(t.Context(), "d", r, chain(issuer))
		must(t, err)
		must(t, e.m.Revoke(t.Context(), "d", 1, ""))
		_, err = e.m.Request(t.Context(), "d", ca.Spec{})
		must(t, err)
		_, err = e.m.Install(t.Context(), "d", r, chain(issuer))
		wantErr(t, err, ca.ErrRevoked)
	})
}

// crossed are CAs whose chains share keys: a new root that cross-certifies the
// old one, an old root that cross-certifies the new one, and one intermediate
// certified by two roots.
func crossed(t *testing.T) (externals []ca.External, keys []crypto.Signer) {
	t.Helper()
	old := makeCA(t, "old root", 3, nil, nil)
	next := makeCA(t, "next root", 3, nil, nil)
	oldByNext := makeCA(t, "old root", 2, &next, old.key)
	nextByOld := makeCA(t, "next root", 2, &old, next.key)
	middle := makeCA(t, "shared intermediate", 1, &old, nil)
	middleByNext := makeCA(t, "shared intermediate", 1, &next, middle.key)
	keys = []crypto.Signer{old.key, next.key, middle.key}
	add := func(root testCA, name string, parent testCA, above ...*x509.Certificate) {
		issuer := makeCA(t, name, 0, &parent, nil)
		keys = append(keys, issuer.key)
		externals = append(externals, ca.External{
			Root: root.cert, Chain: append(chain(issuer.cert), above...), Key: issuer.key,
		})
	}
	add(old, "under old", old)
	add(next, "under old, sent with its cross certificate", old, oldByNext.cert)
	add(next, "under next", next)
	add(old, "under next, sent with its cross certificate", next, nextByOld.cert)
	add(old, "under the intermediate of old", middle, middle.cert)
	add(next, "under the intermediate of next", middle, middleByNext.cert)
	return externals, keys
}

// After Revoke, no certificate made with a key of a revoked generation verifies
// against the bundle, except through a root that was reported. The thief has
// every key and every certificate that ever existed.
func TestNothingRevokedVerifies(t *testing.T) {
	t.Parallel()
	shared := makeCA(t, "shared root", 2, nil, nil)
	var externals []ca.External
	var externalKeys []crypto.Signer
	for i := range 4 {
		ext, issuer := issuerUnder(t, shared, "shared issuer "+strconv.Itoa(i))
		externals, externalKeys = append(externals, ext), append(externalKeys, issuer.key)
	}
	for range 3 {
		s := newSigner(t)
		externals = append(externals, ca.External{Root: s.Root, Chain: chain(s.Issuer), Key: s.IssuerKey})
		externalKeys = append(externalKeys, s.IssuerKey)
	}
	more, moreKeys := crossed(t)
	externals, externalKeys = append(externals, more...), append(externalKeys, moreKeys...)
	for seed := range uint64(200) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			r := mrand.New(mrand.NewPCG(seed, 2)) //nolint:gosec // a repeatable sequence is the point
			l := newLoot()
			for _, k := range externalKeys {
				l.take(k)
			}
			clock := newClock()
			m, err := ca.New(ca.NewMemory(), l, ca.WithClock(clock.Now), ca.WithRetireCheck(confirm))
			must(t, err)
			ctx := t.Context()
			create(t, m, "d", ca.Spec{})
			reported := map[string]bool{} // public keys of roots reported as still trusting
			report := func(gens []ca.Generation, err error) {
				if still, ok := errors.AsType[*ca.StillTrustedError](err); ok {
					// At most two generations are in the bundle at once, so
					// none is left to accept the keys when others are revoked
					// together with this one.
					if len(still.Also) != 0 {
						t.Errorf("Also = %v", still.Also)
					}
					for _, n := range still.ThroughAll {
						reported[string(gens[n-1].Root.RawSubjectPublicKeyInfo)] = true
					}
				}
			}
			var trace []string
			for range 40 {
				gens, err := m.Generations(ctx, "d")
				must(t, err)
				n := int64(max(1, len(gens)-r.IntN(3)))
				var op string
				switch r.IntN(8) {
				case 0, 1:
					op = "announce"
					_, err = m.Announce(ctx, "d", ca.Spec{})
				case 2:
					op = "activate"
					clock.Advance(time.Minute)
					err = m.Activate(ctx, "d", n)
				case 3:
					op = "retire"
					if i := slices.IndexFunc(gens, func(g ca.Generation) bool { return g.State == ca.Retiring }); i >= 0 {
						n = gens[i].Number
						clock.Advance(26 * time.Hour)
					}
					err = m.Retire(ctx, "d", n)
				case 4:
					op = "revoke"
					err = m.Revoke(ctx, "d", n, "")
					report(gens, err)
				case 5, 6:
					// Mostly the chains that share keys.
					i := r.IntN(len(externals))
					if r.IntN(3) > 0 {
						i = len(externals) - 1 - r.IntN(len(more))
					}
					op = "adopt " + strconv.Itoa(i)
					_, err = m.Adopt(ctx, "d", externals[i])
				case 7:
					op = "renew"
					_, err = m.RenewIssuer(ctx, "d")
				}
				trace = append(trace, fmt.Sprintf("%s %d: %v", op, n, err))

				gens, err = m.Generations(ctx, "d")
				must(t, err)
				roots, _, err := m.Roots(ctx, "d")
				must(t, err)
				for i := range gens {
					l.see(gens[i].Chain...)
				}
				for i := range gens {
					g := &gens[i]
					if g.State != ca.Revoked {
						continue
					}
					for j, parent := range append(chain(g.Root), g.Chain...) {
						// A root in the bundle is trusted in its own right,
						// unless the revoked generation signed with its key.
						if j != 1 && slices.ContainsFunc(roots, func(c *x509.Certificate) bool {
							return bytes.Equal(c.RawSubjectPublicKeyInfo, parent.RawSubjectPublicKeyInfo)
						}) {
							continue
						}
						for _, root := range l.accepted(t, parent, roots, clock.Now()) {
							if !reported[string(root.RawSubjectPublicKeyInfo)] {
								t.Fatalf("a key of revoked generation %d (%q) verifies under %s, not reported; %q", g.Number, parent.Subject, root.Subject, trace)
							}
						}
					}
				}
			}
		})
	}
}
