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

// MemoryStore is a [Store] in memory that also implements [TxStore],
// [ScopeStore], [ReauthStore], [ReauthTxStore], [IDStore],
// [ReportStore], [ReportTxStore] and [RetentionStore], for tests, examples and single-process applications that accept losing every session on
// restart. Its zero value is empty and ready to use; it is safe for
// concurrent use. It copies sessions in and out, so callers cannot
// change stored data through a returned value.
type MemoryStore struct {
	mu     sync.Mutex
	rows   map[string]*memoryRow            // by digest
	ids    map[string]*memoryRow            // by session ID
	byUser map[string]map[string]*memoryRow // by user ID, then session ID
}

// memoryRow is one stored session.
type memoryRow struct {
	s    Session
	key  string // the digest
	csrf []byte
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
	if st.rows == nil {
		st.rows = map[string]*memoryRow{}
		st.ids = map[string]*memoryRow{}
		st.byUser = map[string]map[string]*memoryRow{}
	}
	if _, dup := st.rows[string(digest)]; dup {
		return fmt.Errorf("%w: session %s", ErrDuplicate, s.ID)
	}
	if _, dup := st.ids[s.ID]; dup {
		return fmt.Errorf("%w: session %s", ErrDuplicate, s.ID)
	}
	s = s.Clone()
	s.csrf = nil
	row := &memoryRow{s: s, csrf: bytes.Clone(csrfSecret), key: string(digest)}
	st.rows[row.key] = row
	st.ids[s.ID] = row
	if st.byUser[s.UserID] == nil {
		st.byUser[s.UserID] = map[string]*memoryRow{}
	}
	st.byUser[s.UserID][s.ID] = row
	return nil
}

// ByDigest implements [Store.ByDigest].
func (st *MemoryStore) ByDigest(ctx context.Context, digest []byte) (Session, []byte, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, nil, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.rows[string(digest)]
	if !ok {
		return Session{}, nil, ErrNotFound
	}
	return row.s.Clone(), bytes.Clone(row.csrf), nil
}

// Touch implements [Store.Touch].
func (st *MemoryStore) Touch(ctx context.Context, digest []byte, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.rows[string(digest)]
	if !ok {
		return ErrNotFound
	}
	if at.After(row.s.LastSeenAt) {
		row.s.LastSeenAt = at
	}
	return nil
}

// revoke marks row revoked unless it already is.
func (st *MemoryStore) revoke(row *memoryRow, reason string, at time.Time) bool {
	if !row.s.RevokedAt.IsZero() {
		return false
	}
	row.s.RevokedAt, row.s.RevokeReason = at, reason
	return true
}

// Revoke implements [Store.Revoke].
func (st *MemoryStore) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.rows[string(digest)]
	if !ok {
		return ErrNotFound
	}
	if !st.revoke(row, reason, at) {
		return ErrRevoked
	}
	return nil
}

// RevokeID implements [Store.RevokeID].
func (st *MemoryStore) RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error {
	_, err := st.RevokeIDReport(ctx, userID, id, reason, at)
	return err
}

// RevokeIDReport implements [ReportStore].
func (st *MemoryStore) RevokeIDReport(ctx context.Context, userID, id, reason string, at time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.ids[id]
	if !ok || row.s.UserID != userID {
		return false, ErrNotFound
	}
	return st.revoke(row, reason, at), nil
}

// RevokeUser implements [Store.RevokeUser].
func (st *MemoryStore) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var n int64
	for id, row := range st.byUser[userID] {
		if (exceptID == "" || id != exceptID) && st.revoke(row, reason, at) {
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
	for _, row := range st.byUser[userID] {
		if s := &row.s; s.RevokedAt.IsZero() {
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
	return st.purge(ctx, expiredBefore, idleBefore, func(time.Time) bool { return true })
}

// PurgeRetained implements [RetentionStore].
func (st *MemoryStore) PurgeRetained(ctx context.Context, revokedBefore, expiredBefore, idleBefore time.Time) (int64, error) {
	return st.purge(ctx, expiredBefore, idleBefore, func(at time.Time) bool { return !at.After(revokedBefore) })
}

// purge deletes the expired and idle sessions, and the revoked ones
// whose revocation time purgeRevoked accepts.
func (st *MemoryStore) purge(ctx context.Context, expiredBefore, idleBefore time.Time, purgeRevoked func(time.Time) bool) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var n int64
	for key, row := range st.rows {
		s := &row.s
		revoked := !s.RevokedAt.IsZero() && purgeRevoked(s.RevokedAt)
		if !revoked && s.ExpiresAt.After(expiredBefore) && s.LastSeenAt.After(idleBefore) {
			continue
		}
		delete(st.rows, key)
		delete(st.ids, s.ID)
		if users := st.byUser[s.UserID]; users != nil {
			delete(users, s.ID)
			if len(users) == 0 {
				delete(st.byUser, s.UserID)
			}
		}
		n++
	}
	return n, nil
}

// RevokeScope implements [ScopeStore].
func (st *MemoryStore) RevokeScope(ctx context.Context, scope, reason string, at time.Time) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("session: %w", err)
	}
	if scope == "" {
		return 0, fmt.Errorf("%w: empty scope", ErrInvalidInput)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var n int64
	for _, row := range st.rows {
		if row.s.Scope == scope && st.revoke(row, reason, at) {
			n++
		}
	}
	return n, nil
}

// Reauthenticate implements [ReauthStore].
func (st *MemoryStore) Reauthenticate(ctx context.Context, digest []byte, authAt, mfaAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.rows[string(digest)]
	switch {
	case !ok:
		return ErrNotFound
	case !row.s.RevokedAt.IsZero():
		return ErrRevoked
	}
	if authAt.After(row.s.AuthAt) {
		row.s.AuthAt = authAt
	}
	if mfaAt.After(row.s.MFAAt) {
		row.s.MFAAt = mfaAt
	}
	return nil
}

// ReauthenticateTx implements [ReauthTxStore]; it ignores q, which may be nil.
func (st *MemoryStore) ReauthenticateTx(ctx context.Context, _ Querier, digest []byte, authAt, mfaAt time.Time) error {
	return st.Reauthenticate(ctx, digest, authAt, mfaAt)
}

// ByID implements [IDStore].
func (st *MemoryStore) ByID(ctx context.Context, id string) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, fmt.Errorf("session: %w", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row, ok := st.ids[id]
	if !ok {
		return Session{}, ErrNotFound
	}
	return row.s.Clone(), nil
}

// CreateTx implements [TxStore]; it ignores q, which may be nil.
func (st *MemoryStore) CreateTx(ctx context.Context, _ Querier, s Session, digest, csrfSecret []byte) error {
	return st.Create(ctx, s, digest, csrfSecret)
}

// ByDigestTx implements [TxStore]; it ignores q, which may be nil.
func (st *MemoryStore) ByDigestTx(ctx context.Context, _ Querier, digest []byte) (Session, []byte, error) {
	return st.ByDigest(ctx, digest)
}

// RevokeTx implements [TxStore]; it ignores q, which may be nil.
func (st *MemoryStore) RevokeTx(ctx context.Context, _ Querier, digest []byte, reason string, at time.Time) error {
	return st.Revoke(ctx, digest, reason, at)
}

// RevokeIDTx implements [TxStore]; it ignores q, which may be nil.
func (st *MemoryStore) RevokeIDTx(ctx context.Context, _ Querier, userID, id, reason string, at time.Time) error {
	return st.RevokeID(ctx, userID, id, reason, at)
}

// RevokeIDReportTx implements [ReportTxStore]; it ignores q, which may be nil.
func (st *MemoryStore) RevokeIDReportTx(ctx context.Context, _ Querier, userID, id, reason string, at time.Time) (bool, error) {
	return st.RevokeIDReport(ctx, userID, id, reason, at)
}

// RevokeUserTx implements [TxStore]; it ignores q, which may be nil.
func (st *MemoryStore) RevokeUserTx(ctx context.Context, _ Querier, userID, exceptID, reason string, at time.Time) (int64, error) {
	return st.RevokeUser(ctx, userID, exceptID, reason, at)
}
