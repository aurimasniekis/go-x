package oidctest

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
)

// RunStateStore checks the store returned by newStore against the
// [oidc.StateStore] contract, in subtests. newStore must return a new,
// empty store on each call and should register its cleanup with t.Cleanup.
// Times are fixed whole seconds so stores that round to microseconds pass.
func RunStateStore(t *testing.T, newStore func(t *testing.T) oidc.StateStore) {
	t.Helper()
	checks := []struct {
		name string
		fn   func(t *testing.T, st oidc.StateStore)
	}{
		{"RoundTrip", roundTrip},
		{"SingleUse", singleUse},
		{"NotFound", notFound},
		{"Duplicate", duplicate},
		{"Copies", copies},
		{"ConcurrentTake", concurrentTake},
		{"Canceled", canceled},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			t.Helper()
			c.fn(t, newStore(t))
		})
	}
}

func sample(id byte) oidc.FlowState {
	base := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	return oidc.FlowState{
		StateDigest:   bytes.Repeat([]byte{id}, 32),
		NonceDigest:   []byte("nonce-digest"),
		BindingDigest: []byte("binding-digest"),
		Verifier:      []byte("sealed-verifier"),
		ProviderID:    "idp-1",
		Purpose:       "login",
		ReturnTo:      "/home?x=1",
		UserID:        "user-1",
		SessionID:     "session-1",
		RedirectURI:   "https://app.example/callback",
		Reauth:        true,
		StartedAt:     base,
		ExpiresAt:     base.Add(5 * time.Minute),
	}
}

func equal(a, b oidc.FlowState) bool {
	return bytes.Equal(a.StateDigest, b.StateDigest) && bytes.Equal(a.NonceDigest, b.NonceDigest) &&
		bytes.Equal(a.BindingDigest, b.BindingDigest) && bytes.Equal(a.Verifier, b.Verifier) &&
		a.ProviderID == b.ProviderID && a.Purpose == b.Purpose && a.ReturnTo == b.ReturnTo &&
		a.UserID == b.UserID && a.SessionID == b.SessionID && a.RedirectURI == b.RedirectURI &&
		a.Reauth == b.Reauth && a.StartedAt.Equal(b.StartedAt) && a.ExpiresAt.Equal(b.ExpiresAt)
}

func roundTrip(t *testing.T, st oidc.StateStore) {
	t.Helper()
	ctx := t.Context()
	want := sample(1)
	if err := st.Put(ctx, want); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := st.Take(ctx, want.StateDigest)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if !equal(got, want) {
		t.Errorf("Take returned %+v, want %+v", got, want)
	}
}

func singleUse(t *testing.T, st oidc.StateStore) {
	t.Helper()
	ctx := t.Context()
	s := sample(2)
	if err := st.Put(ctx, s); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := st.Take(ctx, s.StateDigest); err != nil {
		t.Fatalf("first Take: %v", err)
	}
	if _, err := st.Take(ctx, s.StateDigest); !errors.Is(err, oidc.ErrStateNotFound) {
		t.Errorf("second Take error = %v, want ErrStateNotFound", err)
	}
}

func notFound(t *testing.T, st oidc.StateStore) {
	t.Helper()
	if _, err := st.Take(t.Context(), []byte("unknown")); !errors.Is(err, oidc.ErrStateNotFound) {
		t.Errorf("Take of unknown digest error = %v, want ErrStateNotFound", err)
	}
}

func duplicate(t *testing.T, st oidc.StateStore) {
	t.Helper()
	ctx := t.Context()
	s := sample(3)
	if err := st.Put(ctx, s); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := st.Put(ctx, s); err == nil {
		t.Error("second Put of the same digest succeeded, want an error")
	}
	if _, err := st.Take(ctx, s.StateDigest); err != nil {
		t.Errorf("Take after rejected duplicate: %v", err)
	}
}

func copies(t *testing.T, st oidc.StateStore) {
	t.Helper()
	ctx := t.Context()
	s := sample(4)
	if err := st.Put(ctx, s); err != nil {
		t.Fatalf("Put: %v", err)
	}
	s.Verifier[0] ^= 0xff
	s.NonceDigest[0] ^= 0xff
	got, err := st.Take(ctx, sample(4).StateDigest)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if !equal(got, sample(4)) {
		t.Error("store kept a reference to the caller's slices")
	}
}

func concurrentTake(t *testing.T, st oidc.StateStore) {
	t.Helper()
	ctx := t.Context()
	s := sample(5)
	if err := st.Put(ctx, s); err != nil {
		t.Fatalf("Put: %v", err)
	}
	const n = 16
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if _, err := st.Take(ctx, s.StateDigest); err == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Errorf("%d concurrent Take calls succeeded, want exactly 1", got)
	}
}

func canceled(t *testing.T, st oidc.StateStore) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := st.Put(ctx, sample(6)); err == nil {
		t.Error("Put with a canceled context succeeded")
	}
	if _, err := st.Take(ctx, sample(6).StateDigest); err == nil {
		t.Error("Take with a canceled context succeeded")
	}
}
