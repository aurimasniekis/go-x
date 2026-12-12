package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// BackoffState is what a [Backoff] remembers about one key.
type BackoffState struct {
	// Failures counts the failures since the key was last reset or
	// forgotten.
	Failures int
	// LastFailure is when the most recent failure was recorded.
	LastFailure time.Time
	// Pending counts attempts started with [Backoff.Attempt] and not yet
	// resolved. They count as failures until they are.
	Pending int
	// LastAttempt is when the most recent attempt was started.
	LastAttempt time.Time
	// Started counts every attempt started since the key was last reset or
	// forgotten. Unlike Pending it never goes down: resolving or
	// withdrawing an attempt leaves it unchanged, so [Backoff.Attempt] can
	// tell that another attempt started between its read and its update.
	Started int
}

// BackoffUpdate is one atomic change to a [BackoffState], applied by
// [BackoffStore.Update]. [BackoffUpdate.Apply] defines its effect.
type BackoffUpdate struct {
	// Now is the time of the change.
	Now time.Time
	// ForgetBefore is the decay cutoff: a stored state whose LastFailure
	// and LastAttempt are both at or before it is forgotten before the
	// change is applied.
	ForgetBefore time.Time
	// Failures is added to the failure count; 1 records a failure.
	Failures int
	// Pending is added to the pending count; 1 starts an attempt, -1
	// resolves one. A positive value also adds to Started.
	Pending int
}

// Apply returns the state that results from applying u to cur, where found
// reports whether the key had a stored state:
//
//   - If the key has no state, or both of its times are at or before
//     u.ForgetBefore, the change starts from a fresh state with zero counts
//     and both times set to u.Now.
//   - u.Failures and u.Pending are added to the counts; a count that would
//     be negative (including a negative stored count) becomes zero.
//   - The state's Started, the monotonic counter of started attempts,
//     grows by u.Pending when that is positive and is otherwise
//     unchanged; a negative stored value counts as zero.
//   - If u.Failures is positive, LastFailure becomes u.Now, unless it is
//     later already. If u.Pending is positive, LastAttempt does the same.
//
// Stores that cannot run the change as one SQL statement can read the
// state, call Apply and write the result in one transaction or
// compare-and-swap.
func (u BackoffUpdate) Apply(cur BackoffState, found bool) BackoffState {
	if !found || stale(cur, u.ForgetBefore) {
		cur = BackoffState{LastFailure: u.Now, LastAttempt: u.Now}
	}
	cur.Failures = max(max(cur.Failures, 0)+u.Failures, 0)
	cur.Pending = max(max(cur.Pending, 0)+u.Pending, 0)
	cur.Started = max(cur.Started, 0)
	if u.Pending > 0 {
		cur.Started += u.Pending
	}
	if u.Failures > 0 && u.Now.After(cur.LastFailure) {
		cur.LastFailure = u.Now
	}
	if u.Pending > 0 && u.Now.After(cur.LastAttempt) {
		cur.LastAttempt = u.Now
	}
	return cur
}

// stale reports whether st has had no failure and no attempt after cutoff.
func stale(st BackoffState, cutoff time.Time) bool {
	return !st.LastFailure.After(cutoff) && !st.LastAttempt.After(cutoff)
}

// BackoffStore keeps [BackoffState] values by key, usually in the
// application's database so that throttling survives restarts and is
// shared between instances. [MemoryStore] is an in-process
// implementation; package ratelimittest checks any implementation.
//
// Implementations must be safe for concurrent use, must apply each
// [BackoffStore.Update] atomically (concurrent updates of one key, from any
// process, never lose a change), should keep times to at least millisecond
// precision, and must treat keys as opaque byte strings (keys can contain
// any characters, including none).
type BackoffStore interface {
	// Get returns the state stored for key. A key with no state returns
	// the zero state, false and a nil error.
	Get(ctx context.Context, key string) (BackoffState, bool, error)
	// Update atomically replaces the state of key with u.Apply(state,
	// found) and returns the new state. In SQL it is a single
	// INSERT ... ON CONFLICT DO UPDATE ... RETURNING statement.
	Update(ctx context.Context, key string, u BackoffUpdate) (BackoffState, error)
	// Reset removes the state of key. Resetting a key with no state is not
	// an error.
	Reset(ctx context.Context, key string) error
}

// MemoryStore is a [BackoffStore] that keeps states in a map in this
// process. Use it in tests and in single-instance applications that can
// accept losing throttling state on restart. It holds one entry per key
// that has failed or been attempted and is not reset; call
// [MemoryStore.Prune] periodically to drop entries that have decayed.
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

// Update applies u to the state of key atomically and returns the new
// state. It returns the context's error, wrapped, if ctx is done.
func (s *MemoryStore) Update(ctx context.Context, key string, u BackoffUpdate) (BackoffState, error) {
	if err := ctx.Err(); err != nil {
		return BackoffState{}, fmt.Errorf("ratelimit: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]BackoffState)
	}
	cur, ok := s.m[key]
	st := u.Apply(cur, ok)
	s.m[key] = st
	return st, nil
}

// Reset removes the state of key. It returns the context's error, wrapped,
// if ctx is done.
func (s *MemoryStore) Reset(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ratelimit: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
	return nil
}

// Prune removes every state whose last failure and last attempt are both
// before cutoff and returns how many it removed. With a [Backoff] using the
// default decay and maximum delay, Prune(now.Add(-DefaultDecay)) drops only
// states the Backoff would forget anyway.
func (s *MemoryStore) Prune(cutoff time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, st := range s.m {
		if st.LastFailure.Before(cutoff) && st.LastAttempt.Before(cutoff) {
			delete(s.m, k)
			n++
		}
	}
	return n
}
