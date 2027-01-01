package approval

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// MemoryStore keeps requests in memory, for tests and single processes. State
// is lost when the process ends, and requests are never removed. The zero
// value is ready to use. It is safe for concurrent use and must not be copied
// after first use.
//
// Its Tx methods ignore q: there is no transaction, and nothing is undone when
// the caller's rolls back.
type MemoryStore struct {
	mu   sync.Mutex
	byID map[string]Request
}

var _ TxStore = (*MemoryStore)(nil)

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Insert implements [Store].
func (s *MemoryStore) Insert(ctx context.Context, r Request, maxPending int, hook Hook) (Request, bool, error) {
	if err := ctx.Err(); err != nil {
		return Request{}, false, fmt.Errorf("approval: insert: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, pending := r.JoinKey(), 0
	for id := range s.byID {
		old := s.byID[id]
		state := old.At(r.CreatedAt).State
		if (state == Pending || state == Approved) && old.JoinKey() == key {
			return cloneRequest(old), false, nil
		}
		if state == Pending && old.Operation.Tenant == r.Operation.Tenant && old.Operation.Requester == r.Operation.Requester {
			pending++
		}
	}
	if pending >= maxPending {
		return Request{}, false, fmt.Errorf("%w: limit %d", ErrTooManyPending, maxPending)
	}
	if _, ok := s.byID[r.ID]; ok {
		return Request{}, false, fmt.Errorf("%w: request ID %q is already used", ErrInvalidOption, r.ID)
	}
	if err := s.put(ctx, r, hook); err != nil {
		return Request{}, false, err
	}
	return cloneRequest(r), true, nil
}

// put runs the hook and stores r. The caller holds the lock.
func (s *MemoryStore) put(ctx context.Context, r Request, hook Hook) error {
	if hook != nil {
		if err := hook(ctx, nil, cloneRequest(r)); err != nil {
			return err
		}
	}
	if s.byID == nil {
		s.byID = map[string]Request{}
	}
	s.byID[r.ID] = cloneRequest(r)
	return nil
}

// Get implements [Store].
func (s *MemoryStore) Get(ctx context.Context, id string) (Request, error) {
	if err := ctx.Err(); err != nil {
		return Request{}, fmt.Errorf("approval: get: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return Request{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return cloneRequest(r), nil
}

// List implements [Store].
func (s *MemoryStore) List(ctx context.Context, f Filter, now time.Time) ([]Request, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	order := func(a, b Request) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	}
	var after *Request
	if f.After != "" {
		r, ok := s.byID[f.After]
		if !ok {
			return nil, nil
		}
		after = &r
	}
	var out []Request
	for id := range s.byID {
		r := s.byID[id]
		if (!f.AllTenants && r.Operation.Tenant != f.Tenant) ||
			(f.Requester != "" && r.Operation.Requester != f.Requester) ||
			(f.Digest != "" && r.Digest != f.Digest) ||
			(f.State != "" && r.At(now).State != f.State) ||
			(after != nil && order(r, *after) <= 0) {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, order)
	out = out[:min(len(out), f.Limit)]
	for i := range out {
		out[i] = cloneRequest(out[i])
	}
	return out, nil
}

// Save implements [Store].
func (s *MemoryStore) Save(ctx context.Context, r Request, add *Decision, hook Hook) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("approval: save: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.byID[r.ID]
	if !ok || old.Version != r.Version {
		return fmt.Errorf("%w: %q", ErrConflict, r.ID)
	}
	next := old
	next.Requirement, next.UsesLeft = r.Requirement, r.UsesLeft
	next.State, next.Step, next.ExpiresAt = r.State, r.Step, r.ExpiresAt
	next.ApprovedAt, next.ClosedAt = r.ApprovedAt, r.ClosedAt
	next.Version++
	if add != nil {
		next.Decisions = append(slices.Clone(old.Decisions), *add)
	}
	return s.put(ctx, next, hook)
}

// Consume implements [Store].
func (s *MemoryStore) Consume(ctx context.Context, c Consumption, hook Hook) (Request, bool, error) {
	if err := ctx.Err(); err != nil {
		return Request{}, false, fmt.Errorf("approval: consume: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[c.ID]
	if !ok || r.State != Approved || r.UsesLeft <= 0 || !c.At.Before(r.ExpiresAt) ||
		r.Digest != c.Digest || r.Requirement.Scope != c.Scope ||
		!r.ApprovedAt.After(c.ApprovedAfter) || r.Requirement.Uses-r.UsesLeft >= c.Limit {
		return Request{}, false, nil
	}
	r.UsesLeft--
	r.Version++
	if r.UsesLeft == 0 {
		r.State, r.ClosedAt = Used, c.At
	}
	if err := s.put(ctx, r, hook); err != nil {
		return Request{}, false, err
	}
	return cloneRequest(r), true, nil
}

// InsertTx implements [TxStore]; q is ignored.
func (s *MemoryStore) InsertTx(ctx context.Context, _ Querier, r Request, maxPending int, hook Hook) (Request, bool, error) {
	return s.Insert(ctx, r, maxPending, hook)
}

// GetTx implements [TxStore]; q is ignored.
func (s *MemoryStore) GetTx(ctx context.Context, _ Querier, id string) (Request, error) {
	return s.Get(ctx, id)
}

// SaveTx implements [TxStore]; q is ignored.
func (s *MemoryStore) SaveTx(ctx context.Context, _ Querier, r Request, add *Decision, hook Hook) error {
	return s.Save(ctx, r, add, hook)
}

// ConsumeTx implements [TxStore]; q is ignored.
func (s *MemoryStore) ConsumeTx(ctx context.Context, _ Querier, c Consumption, hook Hook) (Request, bool, error) {
	return s.Consume(ctx, c, hook)
}

// cloneRequest copies everything a caller could change. Parameters hold only
// what normalize produces.
func cloneRequest(r Request) Request {
	if r.Operation.Parameters != nil {
		r.Operation.Parameters, _ = cloneValue(r.Operation.Parameters).(map[string]any)
	}
	r.Requirement.Steps = slices.Clone(r.Requirement.Steps)
	r.Requirement.AlsoInvalidate = slices.Clone(r.Requirement.AlsoInvalidate)
	r.Decisions = slices.Clone(r.Decisions)
	return r
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := maps.Clone(x)
		for k := range m {
			m[k] = cloneValue(m[k])
		}
		return m
	case []any:
		l := slices.Clone(x)
		for i := range l {
			l[i] = cloneValue(l[i])
		}
		return l
	}
	return v
}
