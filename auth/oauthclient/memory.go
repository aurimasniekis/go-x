package oauthclient

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
)

type accountKey struct{ provider, owner string }

type flowKey struct{ provider, digest string }

// MemoryStore is an in-process [Store], for tests and single-process tools:
// accounts are lost on restart. Create it with [NewMemoryStore]; the zero
// value is not usable. It is safe for concurrent use.
type MemoryStore struct {
	mu       sync.Mutex
	accounts map[accountKey]Record
	flows    map[flowKey]Flow
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore returns an empty [MemoryStore].
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{accounts: map[accountKey]Record{}, flows: map[flowKey]Flow{}}
}

func cloneRecord(r Record) Record {
	r.Scopes = slices.Clone(r.Scopes)
	r.AccessToken = slices.Clone(r.AccessToken)
	r.RefreshToken = slices.Clone(r.RefreshToken)
	return r
}

func cloneFlow(f Flow) Flow {
	f.StateDigest = slices.Clone(f.StateDigest)
	f.Verifier = slices.Clone(f.Verifier)
	return f
}

// lock locks the store unless ctx is done.
func (s *MemoryStore) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("oauthclient: memory store: %w", err)
	}
	s.mu.Lock()
	return nil
}

// Get implements [Store].
func (s *MemoryStore) Get(ctx context.Context, provider, owner string) (Record, error) {
	if err := s.lock(ctx); err != nil {
		return Record{}, err
	}
	defer s.mu.Unlock()
	r, ok := s.accounts[accountKey{provider, owner}]
	if !ok {
		return Record{}, ErrNotConnected
	}
	return cloneRecord(r), nil
}

// Put implements [Store].
func (s *MemoryStore) Put(ctx context.Context, r Record) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	s.accounts[accountKey{r.Provider, r.Owner}] = cloneRecord(r)
	return nil
}

// Replace implements [Store].
func (s *MemoryStore) Replace(ctx context.Context, r Record, oldRev string) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	k := accountKey{r.Provider, r.Owner}
	if cur, ok := s.accounts[k]; !ok || cur.Rev != oldRev {
		return ErrConflict
	}
	s.accounts[k] = cloneRecord(r)
	return nil
}

// Delete implements [Store].
func (s *MemoryStore) Delete(ctx context.Context, provider, owner string) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	delete(s.accounts, accountKey{provider, owner})
	maps.DeleteFunc(s.flows, func(_ flowKey, f Flow) bool { return f.Provider == provider && f.Owner == owner })
	return nil
}

// PutFlow implements [Store].
func (s *MemoryStore) PutFlow(ctx context.Context, f Flow) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	maps.DeleteFunc(s.flows, func(_ flowKey, old Flow) bool { return old.ExpiresAt.Before(f.CreatedAt) })
	s.flows[flowKey{f.Provider, string(f.StateDigest)}] = cloneFlow(f)
	return nil
}

// TakeFlow implements [Store].
func (s *MemoryStore) TakeFlow(ctx context.Context, provider string, stateDigest []byte) (Flow, error) {
	if err := s.lock(ctx); err != nil {
		return Flow{}, err
	}
	defer s.mu.Unlock()
	k := flowKey{provider, string(stateDigest)}
	f, ok := s.flows[k]
	if !ok {
		return Flow{}, ErrInvalidState
	}
	delete(s.flows, k)
	return f, nil
}
