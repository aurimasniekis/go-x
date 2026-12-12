package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// MemoryStore is a [BackoffStore] that keeps states in a map in this
// process. Use it in tests and in single-instance applications that can
// accept losing throttling state on restart. It holds one entry per key
// that has failed and is not reset; call [MemoryStore.Prune] periodically
// to drop entries that have decayed.
//
// A MemoryStore is safe for concurrent use and must not be copied after
// first use. The zero MemoryStore is empty and ready to use.
type MemoryStore struct {
	mu sync.Mutex
	m  map[string]BackoffState
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Get returns the state stored for key. It returns the context's error,
// wrapped, if ctx is done.
func (s *MemoryStore) Get(ctx context.Context, key string) (BackoffState, bool, error) {
	if err := ctx.Err(); err != nil {
		return BackoffState{}, false, fmt.Errorf("ratelimit: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[key]
	return st, ok, nil
}

// Put stores st for key. It returns the context's error, wrapped, if ctx
// is done.
func (s *MemoryStore) Put(ctx context.Context, key string, st BackoffState) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ratelimit: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]BackoffState)
	}
	s.m[key] = st
	return nil
}

// Delete removes the state of key. It returns the context's error,
// wrapped, if ctx is done.
func (s *MemoryStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ratelimit: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
	return nil
}

// Prune removes every state whose last failure is before cutoff and
// returns how many it removed. With a [Backoff] using the default decay
// and maximum delay, Prune(now.Add(-DefaultDecay)) drops only states the
// Backoff would ignore anyway.
func (s *MemoryStore) Prune(cutoff time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, st := range s.m {
		if st.LastFailure.Before(cutoff) {
			delete(s.m, k)
			n++
		}
	}
	return n
}
