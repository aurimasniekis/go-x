package oidc

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// FlowState is what the client remembers between [Client.Start] and
// [Client.Callback]. The state, nonce and browser binding are stored only as
// digests; the PKCE verifier is stored sealed when a [Sealer] is configured.
// Stores persist it as an opaque record keyed by StateDigest.
type FlowState struct {
	// StateDigest is the digest of the state parameter; the store's key.
	StateDigest []byte
	// NonceDigest is the digest of the nonce sent in the authorization request.
	NonceDigest []byte
	// BindingDigest is the digest of the browser-binding cookie value.
	BindingDigest []byte
	// Verifier is the PKCE code verifier, sealed by the configured [Sealer]
	// (plain text when none is configured).
	Verifier []byte
	// ProviderID is the [Provider.ID] the flow was started for.
	ProviderID string
	// Purpose is the caller's label for the flow, for example "login" or
	// "link". The client does not interpret it.
	Purpose string
	// ReturnTo is the sanitized local path to send the user to afterwards.
	ReturnTo string
	// UserID is the signed-in user a link or re-authentication flow belongs
	// to; empty for a login.
	UserID string
	// SessionID is the session a link or re-authentication flow belongs to.
	SessionID string
	// RedirectURI is the redirect URI sent in the authorization request.
	RedirectURI string
	// Reauth reports a flow that asked the provider to authenticate again.
	Reauth bool
	// StartedAt is when the flow started.
	StartedAt time.Time
	// ExpiresAt is when the flow stops being valid.
	ExpiresAt time.Time
}

// StateStore keeps [FlowState] records until the callback arrives. Define
// an implementation over a database or cache with these rules, and check it
// with oidctest.RunStateStore.
//
// Implementations must be safe for concurrent use, and must keep their own
// copy of the slices in a stored or returned record.
type StateStore interface {
	// Put stores st under st.StateDigest. It returns an error if a record
	// with that digest already exists. It may delete expired records.
	Put(ctx context.Context, st FlowState) error
	// Take deletes the record stored under stateDigest and returns it. The
	// delete and the read are one atomic step, so of any number of
	// concurrent calls exactly one succeeds. It returns an error wrapping
	// [ErrStateNotFound] for an unknown or already taken digest. It does not
	// judge expiry: the client does.
	Take(ctx context.Context, stateDigest []byte) (FlowState, error)
}

// Sealer encrypts the PKCE verifier before it reaches the [StateStore].
// aad binds the ciphertext to its flow; Open must fail when it differs from
// the aad given to Seal. A sealer built from an AES-256-GCM key is the
// usual choice. Implementations must be safe for concurrent use.
type Sealer interface {
	// Seal returns the encryption of plaintext, authenticated with aad.
	Seal(aad, plaintext []byte) ([]byte, error)
	// Open reverses Seal; it returns an error for any other aad or for
	// altered ciphertext.
	Open(aad, ciphertext []byte) ([]byte, error)
}

// Defaults of [MemoryStore].
const (
	// DefaultMemoryStoreLimit is the default maximum number of flows a
	// [MemoryStore] holds.
	DefaultMemoryStoreLimit = 10000

	memorySweepEvery = time.Minute
	memorySweepFull  = time.Second
)

// MemoryStore is an in-process [StateStore]. It suits tests and a single
// server process; flows started on one process are not visible to another.
// Expired records are dropped by a sweep that runs at most once a minute
// (once a second while the store is full), judged by the started time of
// the record being stored, and the store holds at most
// [DefaultMemoryStoreLimit] records unless [WithMemoryStoreLimit] says
// otherwise: when full, Put fails with [ErrStoreFull]. Because
// [Client.Start] needs no authentication, rate limit the endpoint that
// calls it, and remember that the limit is global: a per-client limiter
// does not stop many clients together from filling it (see the storage
// guide). The zero value is not usable: create it with [NewMemoryStore].
// A MemoryStore is safe for concurrent use.
type MemoryStore struct {
	limit int

	mu        sync.Mutex
	entries   map[string]FlowState
	lastSweep time.Time
}

// MemoryStoreOption configures [NewMemoryStore].
type MemoryStoreOption func(*MemoryStore)

// WithMemoryStoreLimit sets the maximum number of stored flows. Zero or
// negative values are ignored. Default: [DefaultMemoryStoreLimit].
func WithMemoryStoreLimit(n int) MemoryStoreOption {
	return func(m *MemoryStore) {
		if n > 0 {
			m.limit = n
		}
	}
}

// NewMemoryStore returns an empty [MemoryStore].
func NewMemoryStore(opts ...MemoryStoreOption) *MemoryStore {
	m := &MemoryStore{limit: DefaultMemoryStoreLimit, entries: make(map[string]FlowState)}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Put implements [StateStore]. It sweeps expired records now and then (not
// on every call) and returns [ErrStoreFull] when the store is full of
// unexpired records.
func (m *MemoryStore) Put(ctx context.Context, st FlowState) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("oidc: memory store: %w", err)
	}
	if len(st.StateDigest) == 0 {
		return errEmptyDigest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	every := memorySweepEvery
	if len(m.entries) >= m.limit {
		every = memorySweepFull
	}
	if st.StartedAt.Sub(m.lastSweep) >= every {
		m.lastSweep = st.StartedAt
		for k := range m.entries {
			if m.entries[k].ExpiresAt.Before(st.StartedAt) {
				delete(m.entries, k)
			}
		}
	}
	key := string(st.StateDigest)
	if _, ok := m.entries[key]; ok {
		return errDuplicateFlow
	}
	if len(m.entries) >= m.limit {
		return ErrStoreFull
	}
	m.entries[key] = cloneFlow(st)
	return nil
}

// Take implements [StateStore].
func (m *MemoryStore) Take(ctx context.Context, stateDigest []byte) (FlowState, error) {
	if err := ctx.Err(); err != nil {
		return FlowState{}, fmt.Errorf("oidc: memory store: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.entries[string(stateDigest)]
	if !ok {
		return FlowState{}, ErrStateNotFound
	}
	delete(m.entries, string(stateDigest))
	return st, nil
}

// Purge deletes every record that expired before now and returns how many it
// removed. [MemoryStore.Put] already sweeps now and then; call Purge from a
// periodic job (for example once a minute) so abandoned flows free their
// slots promptly even when no sign-in is starting. It is safe to call
// concurrently with the other methods.
func (m *MemoryStore) Purge(now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k := range m.entries {
		if m.entries[k].ExpiresAt.Before(now) {
			delete(m.entries, k)
			n++
		}
	}
	return n
}

// Len returns the number of stored records, for tests.
func (m *MemoryStore) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

func cloneFlow(st FlowState) FlowState {
	st.StateDigest = append([]byte(nil), st.StateDigest...)
	st.NonceDigest = append([]byte(nil), st.NonceDigest...)
	st.BindingDigest = append([]byte(nil), st.BindingDigest...)
	st.Verifier = append([]byte(nil), st.Verifier...)
	return st
}
