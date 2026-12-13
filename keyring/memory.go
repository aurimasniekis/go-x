package keyring

import (
	"context"
	"slices"
	"sync"
	"time"
)

// MemoryStore is an in-memory [KeyStore] for tests and examples. Its zero
// value is an empty store, ready to use. It is safe for concurrent use.
// Its contents are lost when the process exits, so a [Keyring] over it
// cannot open values sealed by an earlier process.
type MemoryStore struct {
	mu     sync.Mutex
	keys   []Key
	canary *Canary
}

// NewMemoryStore returns an empty [MemoryStore].
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Keys implements [KeyStore]. It fails only when ctx is done.
func (m *MemoryStore) Keys(ctx context.Context) ([]Key, error) {
	if err := ctx.Err(); err != nil {
		return nil, err //nolint:wrapcheck // context errors are returned as they are
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Key, len(m.keys))
	for i := range m.keys {
		out[i] = m.keys[i].clone()
	}
	return out, nil
}

// CreateKey implements [KeyStore].
func (m *MemoryStore) CreateKey(ctx context.Context, k Key) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // context errors are returned as they are
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.find(k.Purpose, k.Version) >= 0 {
		return ErrConflict
	}
	m.keys = append(m.keys, k.clone())
	return nil
}

// RetireKey implements [KeyStore].
func (m *MemoryStore) RetireKey(ctx context.Context, p Purpose, version uint32, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // context errors are returned as they are
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(p, version)
	if i < 0 {
		return ErrNotFound
	}
	if m.keys[i].Retired() {
		return nil
	}
	clear(m.keys[i].Wrapped)
	m.keys[i].Wrapped = nil
	m.keys[i].RetiredAt = at
	return nil
}

// RewrapKey implements [KeyStore].
func (m *MemoryStore) RewrapKey(ctx context.Context, p Purpose, version uint32, fromWrapperID, wrapperID string, wrapped []byte) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // context errors are returned as they are
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(p, version)
	if i < 0 {
		return ErrNotFound
	}
	if m.keys[i].Retired() || m.keys[i].WrapperID != fromWrapperID {
		return ErrConflict
	}
	m.keys[i].WrapperID = wrapperID
	m.keys[i].Wrapped = slices.Clone(wrapped)
	return nil
}

// Canary implements [KeyStore].
func (m *MemoryStore) Canary(ctx context.Context) (Canary, error) {
	if err := ctx.Err(); err != nil {
		return Canary{}, err //nolint:wrapcheck // context errors are returned as they are
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.canary == nil {
		return Canary{}, ErrNotFound
	}
	return Canary{WrapperID: m.canary.WrapperID, Wrapped: slices.Clone(m.canary.Wrapped)}, nil
}

// PutCanary implements [KeyStore].
func (m *MemoryStore) PutCanary(ctx context.Context, c Canary, fromWrapperID string) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // context errors are returned as they are
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case fromWrapperID == "" && m.canary != nil,
		fromWrapperID != "" && (m.canary == nil || m.canary.WrapperID != fromWrapperID):
		return ErrConflict
	}
	m.canary = &Canary{WrapperID: c.WrapperID, Wrapped: slices.Clone(c.Wrapped)}
	return nil
}

// find returns the index of the key, or -1. The caller holds mu.
func (m *MemoryStore) find(p Purpose, version uint32) int {
	return slices.IndexFunc(m.keys, func(k Key) bool { return k.Purpose == p && k.Version == version })
}
