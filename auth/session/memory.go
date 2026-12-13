package session

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// MemoryStore is a [Store] in memory, for tests, examples and
// single-process applications that accept losing every session on
// restart. Its zero value is empty and ready to use; it is safe for
// concurrent use. It copies sessions in and out, so callers cannot
// change stored data through a returned value.
type MemoryStore struct {
	mu   sync.Mutex
	rows []memoryRow
}

// memoryRow is one stored session.
type memoryRow struct {
	s      Session
	digest []byte
	csrf   []byte
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Len returns the number of stored sessions, revoked ones included.
func (st *MemoryStore) Len() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.rows)
}

// Create implements [Store.Create].
func (st *MemoryStore) Create(ctx context.Context, s Session, digest, csrfSecret []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.rows {
		if bytes.Equal(st.rows[i].digest, digest) || st.rows[i].s.ID == s.ID {
			return fmt.Errorf("%w: session %s", ErrDuplicate, s.ID)
		}
	}
	s = s.Clone()
	s.csrf = nil
	st.rows = append(st.rows, memoryRow{s: s, digest: bytes.Clone(digest), csrf: bytes.Clone(csrfSecret)})
	return nil
}

// find returns the index of the row with digest, or -1. st.mu is held.
func (st *MemoryStore) find(digest []byte) int {
	return slices.IndexFunc(st.rows, func(r memoryRow) bool { return bytes.Equal(r.digest, digest) })
}

// ByDigest implements [Store.ByDigest].
func (st *MemoryStore) ByDigest(ctx context.Context, digest []byte) (Session, []byte, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, nil, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	i := st.find(digest)
	if i < 0 {
		return Session{}, nil, ErrNotFound
	}
	return st.rows[i].s.Clone(), bytes.Clone(st.rows[i].csrf), nil
}

// Touch implements [Store.Touch].
func (st *MemoryStore) Touch(ctx context.Context, digest []byte, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	i := st.find(digest)
	if i < 0 {
		return ErrNotFound
	}
	if at.After(st.rows[i].s.LastSeenAt) {
		st.rows[i].s.LastSeenAt = at
	}
	return nil
}

// revoke marks row i revoked unless it already is. st.mu is held.
func (st *MemoryStore) revoke(i int, reason string, at time.Time) bool {
	s := &st.rows[i].s
	if !s.RevokedAt.IsZero() {
		return false
	}
	s.RevokedAt, s.RevokeReason = at, reason
	return true
}

// Revoke implements [Store.Revoke].
func (st *MemoryStore) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	i := st.find(digest)
	if i < 0 {
		return ErrNotFound
	}
	if !st.revoke(i, reason, at) {
		return ErrRevoked
	}
	return nil
}

// RevokeID implements [Store.RevokeID].
func (st *MemoryStore) RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	i := slices.IndexFunc(st.rows, func(r memoryRow) bool { return r.s.ID == id && r.s.UserID == userID })
	if i < 0 {
		return ErrNotFound
	}
	st.revoke(i, reason, at)
	return nil
}

// RevokeUser implements [Store.RevokeUser].
func (st *MemoryStore) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var n int64
	for i := range st.rows {
		s := &st.rows[i].s
		if s.UserID == userID && (exceptID == "" || s.ID != exceptID) && st.revoke(i, reason, at) {
			n++
		}
	}
	return n, nil
}

// List implements [Store.List].
func (st *MemoryStore) List(ctx context.Context, userID string) ([]Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []Session
	for i := range st.rows {
		if s := &st.rows[i].s; s.UserID == userID && s.RevokedAt.IsZero() {
			out = append(out, s.Clone())
		}
	}
	slices.SortFunc(out, func(a, b Session) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// Purge implements [Store.Purge].
func (st *MemoryStore) Purge(ctx context.Context, expiredBefore, idleBefore time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	before := len(st.rows)
	st.rows = slices.DeleteFunc(st.rows, func(r memoryRow) bool {
		return !r.s.RevokedAt.IsZero() || !r.s.ExpiresAt.After(expiredBefore) || !r.s.LastSeenAt.After(idleBefore)
	})
	return int64(before - len(st.rows)), nil
}
