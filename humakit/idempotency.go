package humakit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
)

// IdempotencyKeyInput is the optional Idempotency-Key request header as a huma
// input: embed it in the input of an operation that creates something.
type IdempotencyKeyInput struct {
	Key string `header:"Idempotency-Key" doc:"Retry-safe request: 8-128 printable ASCII characters; a repeat of the same request returns the original result"`
}

// IdempotencyRecord is what an [IdempotencyStore] keeps for a key.
type IdempotencyRecord struct {
	// RequestHash identifies the request that ran, to tell a replay from a
	// different request that reuses the key.
	RequestHash []byte
	// Body is the JSON encoding of the stored result.
	Body []byte
}

// IdempotencyStore keeps results by key. Keys are fixed-length opaque
// strings made by [Idempotent]. Implementations decide how long a record
// lives and must be safe for concurrent use; a record that is gone is simply
// reported as not found.
type IdempotencyStore interface {
	// Get returns the record of key, and false when there is none.
	Get(ctx context.Context, key string) (IdempotencyRecord, bool, error)
	// Put stores the record of key, replacing any earlier one.
	Put(ctx context.Context, key string, rec IdempotencyRecord) error
}

// Idempotency runs functions at most once per Idempotency-Key over a store.
// Requests with the same key run one at a time inside one Idempotency, so a
// client that retries while its first attempt is still running sees the first
// result instead of creating a duplicate; several processes sharing a store
// need a store that guards this itself. The zero value has no store: set
// Store before use. It is safe for concurrent use and must not be copied
// after first use.
type Idempotency struct {
	// Store keeps the results. It must be set.
	Store IdempotencyStore

	mu    sync.Mutex
	locks map[string]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until the lock of key is held and returns its release.
func (ix *Idempotency) lock(key string) func() {
	ix.mu.Lock()
	if ix.locks == nil {
		ix.locks = map[string]*keyLock{}
	}
	l := ix.locks[key]
	if l == nil {
		l = &keyLock{}
		ix.locks[key] = l
	}
	l.refs++
	ix.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		ix.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(ix.locks, key)
		}
		ix.mu.Unlock()
	}
}

// Idempotent runs fn at most once for the same scope and key, and replays its
// result for a repeat of the same request.
//
// scope separates callers and operations, for example the principal and the
// operation ID; the same key in another scope is a different key. request is
// the request's content, hashed through its JSON encoding. With an empty key
// fn simply runs and nothing is stored. Otherwise:
//
//   - no record: fn runs, a successful result is stored and returned with
//     replayed false; an error from fn is returned and not stored, so the
//     client may retry;
//   - a record of the same request: its result is decoded from the store and
//     returned with replayed true, and fn does not run;
//   - a record of a different request: the error matches [apperr.ErrConflict].
//
// A key that is not 8 to 128 printable ASCII characters returns an error
// matching [apperr.ErrInvalid]. Store and JSON failures are returned wrapped.
// If storing the result fails after fn succeeded, the result is still
// returned: the work was done, so failing would only make the client repeat
// it. ctx is passed to the store. ix must have a Store.
func Idempotent[O any](ctx context.Context, ix *Idempotency, scope, key string, request any, fn func() (O, error)) (result O, replayed bool, err error) {
	if key == "" {
		result, err = fn()
		return result, false, err
	}
	if len(key) < 8 || len(key) > 128 || strings.IndexFunc(key, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return result, false, apperr.New(apperr.CodeInvalid, "Idempotency-Key must be 8-128 printable ASCII characters")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return result, false, fmt.Errorf("humakit: encode idempotent request: %w", err)
	}
	hash := sha256.Sum256(body)
	storeKey := fmt.Sprintf("%x", sha256.Sum256([]byte(scope+"\x00"+key)))
	defer ix.lock(storeKey)()

	rec, found, err := ix.Store.Get(ctx, storeKey)
	if err != nil {
		return result, false, fmt.Errorf("humakit: read idempotency record: %w", err)
	}
	if found {
		if !bytes.Equal(rec.RequestHash, hash[:]) {
			return result, false, apperr.New(apperr.CodeConflict, "Idempotency-Key was already used for a different request")
		}
		if err := json.Unmarshal(rec.Body, &result); err != nil {
			return result, false, fmt.Errorf("humakit: decode stored idempotent result: %w", err)
		}
		return result, true, nil
	}
	result, err = fn()
	if err != nil {
		return result, false, err
	}
	stored, err := json.Marshal(result)
	if err != nil {
		return result, false, fmt.Errorf("humakit: encode idempotent result: %w", err)
	}
	_ = ix.Store.Put(ctx, storeKey, IdempotencyRecord{RequestHash: hash[:], Body: stored})
	return result, false, nil
}

// DefaultIdempotencyTTL is how long a [MemoryIdempotencyStore] keeps a record
// unless [WithIdempotencyTTL] says otherwise.
const DefaultIdempotencyTTL = 24 * time.Hour

// MemoryIdempotencyStoreOption configures [NewMemoryIdempotencyStore].
type MemoryIdempotencyStoreOption func(*MemoryIdempotencyStore) error

// WithIdempotencyTTL sets how long records live; the default is
// [DefaultIdempotencyTTL]. A ttl that is not positive makes
// [NewMemoryIdempotencyStore] return [ErrInvalidOption].
func WithIdempotencyTTL(ttl time.Duration) MemoryIdempotencyStoreOption {
	return func(s *MemoryIdempotencyStore) error {
		if ttl <= 0 {
			return fmt.Errorf("%w: idempotency ttl must be positive", ErrInvalidOption)
		}
		s.ttl = ttl
		return nil
	}
}

// WithClock sets the clock used to expire records; the default is
// [time.Now]. A nil now makes [NewMemoryIdempotencyStore] return
// [ErrInvalidOption].
func WithClock(now func() time.Time) MemoryIdempotencyStoreOption {
	return func(s *MemoryIdempotencyStore) error {
		if now == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidOption)
		}
		s.now = now
		return nil
	}
}

// MemoryIdempotencyStore is an [IdempotencyStore] in process memory, for
// tests and single-process servers; records are lost on restart. It is safe for
// concurrent use and must not be copied after first use.
type MemoryIdempotencyStore struct {
	ttl time.Duration
	now func() time.Time

	mu   sync.Mutex
	recs map[string]memRecord
}

type memRecord struct {
	rec     IdempotencyRecord
	expires time.Time
}

// NewMemoryIdempotencyStore returns an empty store with the options applied;
// the default TTL is [DefaultIdempotencyTTL]. It returns an error matching
// [ErrInvalidOption] for an invalid option.
func NewMemoryIdempotencyStore(opts ...MemoryIdempotencyStoreOption) (*MemoryIdempotencyStore, error) {
	s := &MemoryIdempotencyStore{ttl: DefaultIdempotencyTTL, now: time.Now, recs: map[string]memRecord{}}
	for _, o := range opts {
		if err := o(s); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Get returns the record of key unless it has expired. It never fails.
func (s *MemoryIdempotencyStore) Get(_ context.Context, key string) (IdempotencyRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[key]
	if ok && !s.now().Before(r.expires) {
		delete(s.recs, key)
		ok = false
	}
	return r.rec, ok, nil
}

// Put stores the record of key until the TTL has passed and drops expired
// records. It never fails.
func (s *MemoryIdempotencyStore) Put(_ context.Context, key string, rec IdempotencyRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, r := range s.recs {
		if !now.Before(r.expires) {
			delete(s.recs, k)
		}
	}
	s.recs[key] = memRecord{rec: rec, expires: now.Add(s.ttl)}
	return nil
}
