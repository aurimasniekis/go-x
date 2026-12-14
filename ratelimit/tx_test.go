package ratelimit_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// spyQuerier is a Querier no one calls; its identity is what matters.
type spyQuerier struct{ ratelimit.Querier }

// spyStore records the querier of each Tx call and delegates to a memory
// store.
type spyStore struct {
	*ratelimit.MemoryStore
	got []ratelimit.Querier
}

func (s *spyStore) GetTx(ctx context.Context, q ratelimit.Querier, key string) (ratelimit.BackoffState, bool, error) {
	s.got = append(s.got, q)
	return s.MemoryStore.GetTx(ctx, q, key)
}

func (s *spyStore) UpdateTx(ctx context.Context, q ratelimit.Querier, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	s.got = append(s.got, q)
	return s.MemoryStore.UpdateTx(ctx, q, key, u)
}

func (s *spyStore) ResetTx(ctx context.Context, q ratelimit.Querier, key string) error {
	s.got = append(s.got, q)
	return s.MemoryStore.ResetTx(ctx, q, key)
}

func TestTxMethodsPassQuerier(t *testing.T) {
	t.Parallel()
	q := &spyQuerier{}
	tests := []struct {
		name string
		call func(b *ratelimit.Backoff) error
	}{
		{"FailTx", func(b *ratelimit.Backoff) error { return b.FailTx(t.Context(), q, "a", "b") }},
		{"ResetTx", func(b *ratelimit.Backoff) error { return b.ResetTx(t.Context(), q, "a", "b") }},
		{"BlockedTx", func(b *ratelimit.Backoff) error {
			_, _, err := b.BlockedTx(t.Context(), q, "a", "b")
			return err
		}},
		{"attempt FailTx", func(b *ratelimit.Backoff) error {
			a, err := b.Attempt(t.Context(), "a", "b")
			if err != nil {
				return err
			}
			return a.FailTx(t.Context(), q)
		}},
		{"attempt SucceedTx", func(b *ratelimit.Backoff) error {
			a, err := b.Attempt(t.Context(), "a", "b")
			if err != nil {
				return err
			}
			return a.SucceedTx(t.Context(), q, "a")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &spyStore{MemoryStore: ratelimit.NewMemoryStore()}
			if err := tt.call(ratelimit.NewBackoff(s)); err != nil {
				t.Fatalf("%s = %v", tt.name, err)
			}
			if len(s.got) == 0 {
				t.Fatalf("%s made no Tx call", tt.name)
			}
			for _, got := range s.got {
				if got != ratelimit.Querier(q) {
					t.Fatalf("%s passed querier %v; want the caller's", tt.name, got)
				}
			}
		})
	}
}

// plainStore hides the Tx methods of a store.
type plainStore struct{ ratelimit.BackoffStore }

func TestTxUnsupported(t *testing.T) {
	t.Parallel()
	b := ratelimit.NewBackoff(plainStore{ratelimit.NewMemoryStore()})
	a, err := b.Attempt(t.Context(), "k")
	if err != nil || !a.Allowed {
		t.Fatalf("Attempt = %+v, %v", a, err)
	}
	for name, err := range map[string]error{
		"FailTx":         b.FailTx(t.Context(), nil, "k"),
		"ResetTx":        b.ResetTx(t.Context(), nil, "k"),
		"attempt FailTx": a.FailTx(t.Context(), nil),
		"SucceedTx":      a.SucceedTx(t.Context(), nil),
	} {
		if !errors.Is(err, ratelimit.ErrTxUnsupported) {
			t.Errorf("%s = %v; want ErrTxUnsupported", name, err)
		}
	}
	if blocked, _, err := b.BlockedTx(t.Context(), nil, "k"); !blocked || !errors.Is(err, ratelimit.ErrTxUnsupported) {
		t.Errorf("BlockedTx = %v, %v; want true, ErrTxUnsupported", blocked, err)
	}
}

func TestTxZeroBackoff(t *testing.T) {
	t.Parallel()
	var b ratelimit.Backoff
	if err := b.FailTx(t.Context(), nil, "k"); !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("FailTx = %v; want ErrNoStore", err)
	}
	if err := b.ResetTx(t.Context(), nil, "k"); !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("ResetTx = %v; want ErrNoStore", err)
	}
	if blocked, _, err := b.BlockedTx(t.Context(), nil, "k"); !blocked || !errors.Is(err, ratelimit.ErrNoStore) {
		t.Errorf("BlockedTx = %v, %v; want true, ErrNoStore", blocked, err)
	}
	var a ratelimit.BackoffAttempt
	if err := a.FailTx(t.Context(), nil); err != nil {
		t.Errorf("zero attempt FailTx = %v; want nil", err)
	}
	if err := a.SucceedTx(t.Context(), nil); err != nil {
		t.Errorf("zero attempt SucceedTx = %v; want nil", err)
	}
}

// *sql.DB, *sql.Tx and *sql.Conn must satisfy Querier.
var (
	_ ratelimit.Querier = (*sql.DB)(nil)
	_ ratelimit.Querier = (*sql.Tx)(nil)
	_ ratelimit.Querier = (*sql.Conn)(nil)
)
