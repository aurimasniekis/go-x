package oidc_test

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
)

const callbackURI = "https://app.example/callback"

// fakeClock is a manually advanced clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// recordingStore wraps a store and remembers what was put.
type recordingStore struct {
	oidc.StateStore
	mu  sync.Mutex
	put []oidc.FlowState
}

func (r *recordingStore) Put(ctx context.Context, st oidc.FlowState) error {
	r.mu.Lock()
	r.put = append(r.put, st)
	r.mu.Unlock()
	return r.StateStore.Put(ctx, st)
}

type gcmSealer struct{ aead cipher.AEAD }

func newSealer(tb testing.TB) *gcmSealer {
	tb.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		tb.Fatal(err)
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		tb.Fatal(err)
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		tb.Fatal(err)
	}
	return &gcmSealer{aead: g}
}

func (s *gcmSealer) Seal(aad, pt []byte) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.aead.Seal(nonce, nonce, pt, aad), nil
}

func (s *gcmSealer) Open(aad, ct []byte) ([]byte, error) {
	n := s.aead.NonceSize()
	if len(ct) < n {
		return nil, errors.New("short ciphertext")
	}
	return s.aead.Open(nil, ct[:n], ct[n:], aad)
}

// env bundles an IDP, a client and a provider.
type env struct {
	idp   *oidctest.IDP
	c     *oidc.Client
	p     oidc.Provider
	store *recordingStore
	clock *fakeClock
}

func newEnv(t *testing.T, opts ...oidc.Option) *env {
	t.Helper()
	clock := newClock()
	idp := oidctest.New(t, oidctest.WithClock(clock.Now))
	store := &recordingStore{StateStore: oidc.NewMemoryStore()}
	all := append([]oidc.Option{
		oidc.WithRedirectURI(callbackURI),
		oidc.WithNetPolicy(idp.NetPolicy()),
		oidc.WithClock(clock.Now),
	}, opts...)
	return &env{idp: idp, c: oidc.NewClient(store, all...), p: idp.Provider("idp-1"), store: store, clock: clock}
}

// login runs a whole flow with the given start input.
func (e *env) login(t *testing.T, in oidc.StartInput) (*oidc.Result, error) {
	t.Helper()
	start, err := e.c.Start(t.Context(), e.p, in)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return e.c.Callback(t.Context(), e.p, e.idp.Follow(t.Context(), start))
}
