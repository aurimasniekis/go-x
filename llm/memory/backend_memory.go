package memory

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sync"
)

// Memory is an in-memory backend implementing [Blobs], [BlobLister] and
// [Heads], for tests and ephemeral use. Create it with [NewMemory]. It is safe
// for concurrent use; contents are lost with the value.
type Memory struct {
	mu    sync.Mutex
	blobs map[string]map[sum][]byte
	heads map[string]string
}

// NewMemory returns an empty in-memory backend.
func NewMemory() *Memory {
	return &Memory{blobs: map[string]map[sum][]byte{}, heads: map[string]string{}}
}

// Put implements [Blobs]. The data is copied.
func (m *Memory) Put(ctx context.Context, scope Scope, s [32]byte, data []byte) error {
	if err := memCheck(ctx, scope); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := scope.String()
	if m.blobs[k] == nil {
		m.blobs[k] = map[sum][]byte{}
	}
	if _, ok := m.blobs[k][s]; !ok {
		m.blobs[k][s] = bytes.Clone(data)
	}
	return nil
}

// Get implements [Blobs]. The result is a copy.
func (m *Memory) Get(ctx context.Context, scope Scope, s [32]byte) ([]byte, error) {
	if err := memCheck(ctx, scope); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.blobs[scope.String()][s]
	if !ok {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrNotFound, hexOf(s), scope)
	}
	return bytes.Clone(d), nil
}

// List implements [BlobLister]: the sums in sorted order.
func (m *Memory) List(ctx context.Context, scope Scope) iter.Seq2[[32]byte, error] {
	return func(yield func([32]byte, error) bool) {
		if err := memCheck(ctx, scope); err != nil {
			yield(sum{}, err)
			return
		}
		m.mu.Lock()
		keys := slices.SortedFunc(maps.Keys(m.blobs[scope.String()]), func(a, b sum) int { return bytes.Compare(a[:], b[:]) })
		m.mu.Unlock()
		for _, k := range keys {
			if !yield(k, nil) {
				return
			}
		}
	}
}

// Delete implements [BlobLister].
func (m *Memory) Delete(ctx context.Context, scope Scope, s [32]byte) error {
	if err := memCheck(ctx, scope); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blobs[scope.String()], s)
	return nil
}

// Head implements [Heads].
func (m *Memory) Head(ctx context.Context, scope Scope) (string, error) {
	if err := memCheck(ctx, scope); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.heads[scope.String()], nil
}

// Swap implements [Heads].
func (m *Memory) Swap(ctx context.Context, scope Scope, old, next string) error {
	if err := memCheck(ctx, scope); err != nil {
		return err
	}
	if next == "" {
		return fmt.Errorf("%w: empty next revision", ErrInvalidOption)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := scope.String()
	if m.heads[k] != old {
		return fmt.Errorf("%w: %s", ErrHeadMoved, scope)
	}
	m.heads[k] = next
	return nil
}

func memCheck(ctx context.Context, scope Scope) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return checkBackendScope(scope)
}
