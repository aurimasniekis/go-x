package ca

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// Memory is a [Store] that keeps documents in memory, for tests and for CAs
// that need not survive a restart. The zero Memory is ready to use and safe
// for concurrent use.
type Memory struct {
	mu   sync.Mutex
	docs map[string]memoryDoc
}

type memoryDoc struct {
	doc     []byte
	version int64
}

// NewMemory returns an empty Memory.
func NewMemory() *Memory { return &Memory{} }

// Load implements [Store].
func (s *Memory) Load(ctx context.Context, domain string) ([]byte, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, fmt.Errorf("ca: store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.docs[domain]
	return slices.Clone(d.doc), d.version, nil
}

// Save implements [Store].
func (s *Memory) Save(ctx context.Context, domain string, doc []byte, have int64) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ca: store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs[domain].version != have {
		return ErrConflict
	}
	if s.docs == nil {
		s.docs = map[string]memoryDoc{}
	}
	s.docs[domain] = memoryDoc{doc: slices.Clone(doc), version: have + 1}
	return nil
}

// Domains implements [Store], in sorted order.
func (s *Memory) Domains(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ca: store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.docs)), nil
}
