package token

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// MemoryStore is a [Store] that keeps records in memory, for tests,
// examples and single-process tools. Records are lost when the process
// exits.
//
// The zero MemoryStore is empty and ready to use. It is safe for
// concurrent use and must not be copied after first use. Scopes are
// stored as given (a shallow copy); do not mutate a scope after passing
// it in.
type MemoryStore[S any] struct {
	mu       sync.Mutex
	byID     map[string]*memoryEntry[S]
	byDigest map[string]string
	byPublic map[string]string
}

// memoryEntry is one stored record.
type memoryEntry[S any] struct {
	rec Record[S]
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore[S any]() *MemoryStore[S] { return &MemoryStore[S]{} }

// Insert implements [Store.Insert].
func (s *MemoryStore[S]) Insert(ctx context.Context, r Record[S], digest []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID == nil {
		s.byID = make(map[string]*memoryEntry[S])
		s.byDigest = make(map[string]string)
		s.byPublic = make(map[string]string)
	}
	if _, ok := s.byID[r.ID]; ok {
		return fmt.Errorf("%w: id %q", ErrDuplicate, r.ID)
	}
	if _, ok := s.byDigest[string(digest)]; ok && len(digest) > 0 {
		return fmt.Errorf("%w: digest", ErrDuplicate)
	}
	if _, ok := s.byPublic[r.PublicID]; ok && r.PublicID != "" {
		return fmt.Errorf("%w: public id %q", ErrDuplicate, r.PublicID)
	}
	s.byID[r.ID] = &memoryEntry[S]{rec: clone(r)}
	if len(digest) > 0 {
		s.byDigest[string(digest)] = r.ID
	}
	if r.PublicID != "" {
		s.byPublic[r.PublicID] = r.ID
	}
	return nil
}

// Get implements [Store.Get].
func (s *MemoryStore[S]) Get(ctx context.Context, id string) (Record[S], error) {
	if err := ctx.Err(); err != nil {
		return Record[S]{}, fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[id]
	if !ok {
		return Record[S]{}, fmt.Errorf("%w: id %q", ErrNotFound, id)
	}
	return clone(e.rec), nil
}

// ByDigest implements [Store.ByDigest].
func (s *MemoryStore[S]) ByDigest(ctx context.Context, digest []byte) (Record[S], error) {
	if err := ctx.Err(); err != nil {
		return Record[S]{}, fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byDigest[string(digest)]
	if !ok {
		return Record[S]{}, ErrNotFound
	}
	return clone(s.byID[id].rec), nil
}

// ByPublicID implements [PublicIDStore.ByPublicID].
func (s *MemoryStore[S]) ByPublicID(ctx context.Context, publicID string) (Record[S], error) {
	if err := ctx.Err(); err != nil {
		return Record[S]{}, fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byPublic[publicID]
	if !ok {
		return Record[S]{}, ErrNotFound
	}
	return clone(s.byID[id].rec), nil
}

// Touch implements [Store.Touch].
func (s *MemoryStore[S]) Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, ifBefore time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[id]
	if !ok {
		return fmt.Errorf("%w: id %q", ErrNotFound, id)
	}
	if e.rec.LastUsedAt.IsZero() || e.rec.LastUsedAt.Before(ifBefore) {
		e.rec.LastUsedAt, e.rec.LastUsedIP = at, ip
	}
	return nil
}

// Revoke implements [Store.Revoke].
func (s *MemoryStore[S]) Revoke(ctx context.Context, id string, at time.Time) error {
	_, err := s.RevokeReport(ctx, id, at)
	return err
}

// RevokeReport implements [RevokeReporter.RevokeReport].
func (s *MemoryStore[S]) RevokeReport(ctx context.Context, id string, at time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[id]; !ok {
		return false, fmt.Errorf("%w: id %q", ErrNotFound, id)
	}
	ended := false
	// Walk the tree breadth first; seen guards against cycles in
	// hand-made data.
	queue, seen := []string{id}, map[string]bool{id: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if e := s.byID[cur]; e.rec.RevokedAt.IsZero() {
			e.rec.RevokedAt = at
			ended = true
		}
		for cid, c := range s.byID {
			if c.rec.ParentID == cur && !seen[cid] {
				seen[cid] = true
				queue = append(queue, cid)
			}
		}
	}
	return ended, nil
}

// List implements [Store.List].
func (s *MemoryStore[S]) List(ctx context.Context, f Filter) ([]Record[S], error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record[S]
	for _, e := range s.byID {
		if matches(f, e.rec.OwnerID, e.rec.ParentID, e.rec.Purpose, e.rec.Revoked()) {
			out = append(out, clone(e.rec))
		}
	}
	slices.SortFunc(out, func(a, b Record[S]) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

// Update implements [Updater.Update].
func (s *MemoryStore[S]) Update(ctx context.Context, id string, fn func(*Record[S]) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("token: memory store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.byID[id]
	if !ok {
		return fmt.Errorf("%w: id %q", ErrNotFound, id)
	}
	r := clone(e.rec)
	if err := fn(&r); err != nil {
		return err
	}
	e.rec.Name, e.rec.ExpiresAt = r.Name, r.ExpiresAt
	return nil
}

// The Tx methods ignore q: the memory store has no transaction, so they
// behave like the plain methods and q may be nil.

// InsertTx implements [TxStore.InsertTx].
func (s *MemoryStore[S]) InsertTx(ctx context.Context, _ Querier, r Record[S], digest []byte) error {
	return s.Insert(ctx, r, digest)
}

// GetTx implements [TxStore.GetTx].
func (s *MemoryStore[S]) GetTx(ctx context.Context, _ Querier, id string) (Record[S], error) {
	return s.Get(ctx, id)
}

// ListTx implements [TxStore.ListTx].
func (s *MemoryStore[S]) ListTx(ctx context.Context, _ Querier, f Filter) ([]Record[S], error) {
	return s.List(ctx, f)
}

// RevokeTx implements [TxStore.RevokeTx].
func (s *MemoryStore[S]) RevokeTx(ctx context.Context, _ Querier, id string, at time.Time) error {
	return s.Revoke(ctx, id, at)
}

// RevokeReportTx implements [TxRevokeReporter.RevokeReportTx].
func (s *MemoryStore[S]) RevokeReportTx(ctx context.Context, _ Querier, id string, at time.Time) (bool, error) {
	return s.RevokeReport(ctx, id, at)
}

// UpdateTx implements [TxUpdater.UpdateTx].
func (s *MemoryStore[S]) UpdateTx(ctx context.Context, _ Querier, id string, fn func(*Record[S]) error) error {
	return s.Update(ctx, id, fn)
}

var (
	_ PublicIDStore[struct{}] = (*MemoryStore[struct{}])(nil)

	_ TxStore[struct{}]   = (*MemoryStore[struct{}])(nil)
	_ Updater[struct{}]   = (*MemoryStore[struct{}])(nil)
	_ TxUpdater[struct{}] = (*MemoryStore[struct{}])(nil)

	_ RevokeReporter[struct{}]   = (*MemoryStore[struct{}])(nil)
	_ TxRevokeReporter[struct{}] = (*MemoryStore[struct{}])(nil)
)

// clone copies a record so callers cannot change stored slices.
func clone[S any](r Record[S]) Record[S] {
	r.CIDRs = slices.Clone(r.CIDRs)
	return r
}
