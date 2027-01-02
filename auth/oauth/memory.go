package oauth

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// MemoryStore is a [Store] that keeps everything in memory, for tests,
// examples and single-process tools. Records are lost when the process
// exits. The zero MemoryStore is ready to use; it is safe for concurrent
// use and must not be copied after first use. Grant payloads are stored as
// given (a shallow copy).
//
// MemoryStore also implements [ClientSecretStore], [GrantStore],
// [ManagedClientStore] and [RefreshRepeatStore].
//
// MemoryStore implements [TxStore] so that the transactional methods of a
// [Server] can be used in tests. It ignores the querier and has no rollback:
// a write stays even when the caller's transaction does not commit.
type MemoryStore[S any] struct {
	// MaxRequests caps live pending requests; PutRequest returns
	// [ErrStoreFull] beyond it. Zero means 10000. Set it before first use.
	MaxRequests int

	mu       sync.Mutex
	clients  map[string]Client
	requests map[string]PendingRequest
	codes    map[string]CodeRecord
	grants   map[string]Grant[S]
	tokens   map[string]TokenRecord
}

const defaultMaxRequests = 10000

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore[S any]() *MemoryStore[S] { return &MemoryStore[S]{} }

func (m *MemoryStore[S]) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("oauth: memory store: %w", err)
	}
	m.mu.Lock()
	if m.clients == nil {
		m.clients = map[string]Client{}
		m.requests = map[string]PendingRequest{}
		m.codes = map[string]CodeRecord{}
		m.grants = map[string]Grant[S]{}
		m.tokens = map[string]TokenRecord{}
	}
	return nil
}

func notFound(what string) error { return fmt.Errorf("%w: %s", ErrNotFound, what) }

func cloneClient(c Client) Client {
	c.RedirectURIs = slices.Clone(c.RedirectURIs)
	c.Scopes = slices.Clone(c.Scopes)
	c.SecretDigest = slices.Clone(c.SecretDigest)
	c.OldSecretDigest = slices.Clone(c.OldSecretDigest)
	return c
}

func cloneRequest(r PendingRequest) PendingRequest {
	r.Scopes = slices.Clone(r.Scopes)
	return r
}

func cloneGrant[S any](g Grant[S]) Grant[S] {
	g.Scopes = slices.Clone(g.Scopes)
	return g
}

// PutClient implements [Store.PutClient].
func (m *MemoryStore[S]) PutClient(ctx context.Context, c Client) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	m.clients[c.ID] = cloneClient(c)
	return nil
}

// Client implements [Store.Client].
func (m *MemoryStore[S]) Client(ctx context.Context, id string) (Client, error) {
	if err := m.lock(ctx); err != nil {
		return Client{}, err
	}
	defer m.mu.Unlock()
	c, ok := m.clients[id]
	if !ok {
		return Client{}, notFound("client")
	}
	return cloneClient(c), nil
}

// RotateClientSecret implements [ClientSecretStore.RotateClientSecret].
func (m *MemoryStore[S]) RotateClientSecret(ctx context.Context, id string, digest []byte, oldExpiresAt time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	c, ok := m.clients[id]
	if !ok {
		return notFound("client")
	}
	c.OldSecretDigest = nil
	if !oldExpiresAt.IsZero() {
		c.OldSecretDigest = c.SecretDigest
	}
	c.SecretDigest, c.OldSecretExpiresAt = slices.Clone(digest), oldExpiresAt
	m.clients[id] = c
	return nil
}

// MarkClientUsed implements [ClientSecretStore.MarkClientUsed].
func (m *MemoryStore[S]) MarkClientUsed(ctx context.Context, id string, at time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	c, ok := m.clients[id]
	if !ok {
		return notFound("client")
	}
	c.LastUsedAt = at
	m.clients[id] = c
	return nil
}

// CountUnusedClients implements [Store.CountUnusedClients].
func (m *MemoryStore[S]) CountUnusedClients(ctx context.Context) (int, error) {
	if err := m.lock(ctx); err != nil {
		return 0, err
	}
	defer m.mu.Unlock()
	n := 0
	for id := range m.clients {
		if c := m.clients[id]; c.LastUsedAt.IsZero() && !c.Managed {
			n++
		}
	}
	return n, nil
}

// EvictOldestUnused implements [Store.EvictOldestUnused].
func (m *MemoryStore[S]) EvictOldestUnused(ctx context.Context, n int) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	var unused []Client
	for id := range m.clients {
		if c := m.clients[id]; c.LastUsedAt.IsZero() && !c.Managed {
			unused = append(unused, c)
		}
	}
	slices.SortFunc(unused, func(a, b Client) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	for i := 0; i < n && i < len(unused); i++ {
		delete(m.clients, unused[i].ID)
	}
	return nil
}

// InsertClient implements [ManagedClientStore.InsertClient].
func (m *MemoryStore[S]) InsertClient(ctx context.Context, c Client) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if _, ok := m.clients[c.ID]; ok {
		return fmt.Errorf("%w: %s", ErrClientExists, c.ID)
	}
	m.clients[c.ID] = cloneClient(c)
	return nil
}

// UpdateClient implements [ManagedClientStore.UpdateClient].
func (m *MemoryStore[S]) UpdateClient(ctx context.Context, c Client) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	cur, ok := m.clients[c.ID]
	if !ok {
		return notFound("client")
	}
	cur.Name, cur.URI, cur.NoRefresh = c.Name, c.URI, c.NoRefresh
	cur.RedirectURIs, cur.Scopes = slices.Clone(c.RedirectURIs), slices.Clone(c.Scopes)
	m.clients[c.ID] = cur
	return nil
}

// DeleteClient implements [ManagedClientStore.DeleteClient].
func (m *MemoryStore[S]) DeleteClient(ctx context.Context, id string) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if _, ok := m.clients[id]; !ok {
		return notFound("client")
	}
	delete(m.clients, id)
	return nil
}

// FindClients implements [ManagedClientStore.FindClients].
func (m *MemoryStore[S]) FindClients(ctx context.Context, f ClientFilter) ([]Client, error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	f = f.normalized()
	newest := func(a, b Client) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	}
	before := Client{CreatedAt: f.Before.At, ID: f.Before.ID}
	var out []Client
	for id := range m.clients {
		c := m.clients[id]
		if (f.Managed != nil && c.Managed != *f.Managed) || (!f.Before.IsZero() && newest(c, before) <= 0) {
			continue
		}
		out = append(out, cloneClient(c))
	}
	slices.SortFunc(out, newest)
	return out[:min(len(out), f.Limit)], nil
}

// PutRequest implements [Store.PutRequest].
func (m *MemoryStore[S]) PutRequest(ctx context.Context, digest []byte, r PendingRequest) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if _, ok := m.requests[string(digest)]; !ok && len(m.requests) >= cmp.Or(m.MaxRequests, defaultMaxRequests) {
		// Expired requests make room; r.CreatedAt is the current time.
		for k := range m.requests {
			if m.requests[k].ExpiresAt.Before(r.CreatedAt) {
				delete(m.requests, k)
			}
		}
		if len(m.requests) >= cmp.Or(m.MaxRequests, defaultMaxRequests) {
			return ErrStoreFull
		}
	}
	m.requests[string(digest)] = cloneRequest(r)
	return nil
}

// Request implements [Store.Request].
func (m *MemoryStore[S]) Request(ctx context.Context, digest []byte) (PendingRequest, error) {
	if err := m.lock(ctx); err != nil {
		return PendingRequest{}, err
	}
	defer m.mu.Unlock()
	r, ok := m.requests[string(digest)]
	if !ok {
		return PendingRequest{}, notFound("request")
	}
	return cloneRequest(r), nil
}

// TakeRequest implements [Store.TakeRequest].
func (m *MemoryStore[S]) TakeRequest(ctx context.Context, digest []byte) (PendingRequest, error) {
	if err := m.lock(ctx); err != nil {
		return PendingRequest{}, err
	}
	defer m.mu.Unlock()
	r, ok := m.requests[string(digest)]
	if !ok {
		return PendingRequest{}, notFound("request")
	}
	delete(m.requests, string(digest))
	return cloneRequest(r), nil
}

// PutCode implements [Store.PutCode].
func (m *MemoryStore[S]) PutCode(ctx context.Context, digest []byte, c CodeRecord) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	m.codes[string(digest)] = c
	return nil
}

// Code implements [Store.Code].
func (m *MemoryStore[S]) Code(ctx context.Context, digest []byte) (CodeRecord, error) {
	if err := m.lock(ctx); err != nil {
		return CodeRecord{}, err
	}
	defer m.mu.Unlock()
	c, ok := m.codes[string(digest)]
	if !ok {
		return CodeRecord{}, notFound("code")
	}
	return c, nil
}

// TakeCode implements [Store.TakeCode].
func (m *MemoryStore[S]) TakeCode(ctx context.Context, digest []byte, at time.Time) (CodeRecord, error) {
	if err := m.lock(ctx); err != nil {
		return CodeRecord{}, err
	}
	defer m.mu.Unlock()
	c, ok := m.codes[string(digest)]
	if !ok {
		return CodeRecord{}, notFound("code")
	}
	if c.UsedAt.IsZero() {
		used := c
		used.UsedAt = at.UTC()
		m.codes[string(digest)] = used
	}
	return c, nil
}

// PutGrant implements [Store.PutGrant].
func (m *MemoryStore[S]) PutGrant(ctx context.Context, g Grant[S]) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	m.grants[g.ID] = cloneGrant(g)
	return nil
}

// Grant implements [Store.Grant].
func (m *MemoryStore[S]) Grant(ctx context.Context, id string) (Grant[S], error) {
	if err := m.lock(ctx); err != nil {
		return Grant[S]{}, err
	}
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return Grant[S]{}, notFound("grant")
	}
	return cloneGrant(g), nil
}

// RevokeGrant implements [Store.RevokeGrant].
func (m *MemoryStore[S]) RevokeGrant(ctx context.Context, id string, at time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return notFound("grant")
	}
	if g.RevokedAt.IsZero() {
		g.RevokedAt = at
		m.grants[id] = g
	}
	return nil
}

// ListGrants implements [Store.ListGrants].
func (m *MemoryStore[S]) ListGrants(ctx context.Context, userID string) ([]Grant[S], error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	var out []Grant[S]
	for _, g := range m.grants {
		if g.UserID == userID && g.RevokedAt.IsZero() {
			out = append(out, cloneGrant(g))
		}
	}
	slices.SortFunc(out, func(a, b Grant[S]) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	return out, nil
}

// PutToken implements [Store.PutToken].
func (m *MemoryStore[S]) PutToken(ctx context.Context, digest []byte, t TokenRecord) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	m.tokens[string(digest)] = t
	return nil
}

// TokenByDigest implements [Store.TokenByDigest].
func (m *MemoryStore[S]) TokenByDigest(ctx context.Context, digest []byte) (TokenRecord, error) {
	if err := m.lock(ctx); err != nil {
		return TokenRecord{}, err
	}
	defer m.mu.Unlock()
	t, ok := m.tokens[string(digest)]
	if !ok {
		return TokenRecord{}, notFound("token")
	}
	return t, nil
}

// MarkRefreshUsed implements [Store.MarkRefreshUsed].
func (m *MemoryStore[S]) MarkRefreshUsed(ctx context.Context, id string, at time.Time) (bool, error) {
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	for k := range m.tokens {
		t := m.tokens[k]
		if t.ID != id {
			continue
		}
		if !t.UsedAt.IsZero() {
			return false, nil
		}
		t.UsedAt = at
		m.tokens[k] = t
		return true, nil
	}
	return false, notFound("token")
}

// tokenByID returns the key and record of the token with this ID. The caller
// holds the lock.
func (m *MemoryStore[S]) tokenByID(id string) (string, TokenRecord, bool) {
	for k := range m.tokens {
		if t := m.tokens[k]; t.ID == id {
			return k, t, true
		}
	}
	return "", TokenRecord{}, false
}

// RotateRefresh implements [RefreshRepeatStore.RotateRefresh].
func (m *MemoryStore[S]) RotateRefresh(ctx context.Context, id string, at, repeatUntil time.Time) (bool, error) {
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	k, t, ok := m.tokenByID(id)
	if !ok {
		return false, notFound("token")
	}
	if !t.UsedAt.IsZero() {
		return false, nil
	}
	t.UsedAt, t.RepeatUntil = at, repeatUntil
	m.tokens[k] = t
	return true, nil
}

// ClaimRepeat implements [RefreshRepeatStore.ClaimRepeat].
func (m *MemoryStore[S]) ClaimRepeat(ctx context.Context, id string, at, overlapFrom time.Time, limit int) (bool, error) {
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	k, t, ok := m.tokenByID(id)
	if !ok {
		return false, notFound("token")
	}
	if !at.Before(t.RepeatUntil) || t.Repeats >= limit || t.ReplacementID != "" ||
		(!t.ReplacementUsedAt.IsZero() && !t.UsedAt.After(overlapFrom)) {
		return false, nil
	}
	t.Repeats++
	m.tokens[k] = t
	return true, nil
}

// AdoptReplacement implements [RefreshRepeatStore.AdoptReplacement].
func (m *MemoryStore[S]) AdoptReplacement(ctx context.Context, parentID, id string, at time.Time) (bool, error) {
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	k, t, ok := m.tokenByID(parentID)
	if !ok {
		return false, notFound("token")
	}
	if t.ReplacementID != "" && t.ReplacementID != id {
		return false, nil
	}
	t.ReplacementID = id
	if t.ReplacementUsedAt.IsZero() {
		t.ReplacementUsedAt = at
	}
	m.tokens[k] = t
	return true, nil
}

// MarkReplacementUsed implements [RefreshRepeatStore.MarkReplacementUsed].
func (m *MemoryStore[S]) MarkReplacementUsed(ctx context.Context, parentID, id string, at time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if k, t, ok := m.tokenByID(parentID); ok && t.ReplacementUsedAt.IsZero() {
		t.ReplacementUsedAt = at
		m.tokens[k] = t
	}
	if k, t, ok := m.tokenByID(id); ok && t.UsedAt.IsZero() {
		t.UsedAt = at
		m.tokens[k] = t
	}
	return nil
}

// RotateRefreshTx implements [RefreshRepeatStore]; it ignores q, which may be
// nil.
func (m *MemoryStore[S]) RotateRefreshTx(ctx context.Context, _ Querier, id string, at, repeatUntil time.Time) (bool, error) {
	return m.RotateRefresh(ctx, id, at, repeatUntil)
}

// ClaimRepeatTx implements [RefreshRepeatStore]; it ignores q, which may be
// nil.
func (m *MemoryStore[S]) ClaimRepeatTx(ctx context.Context, _ Querier, id string, at, overlapFrom time.Time, limit int) (bool, error) {
	return m.ClaimRepeat(ctx, id, at, overlapFrom, limit)
}

// AdoptReplacementTx implements [RefreshRepeatStore]; it ignores q, which may
// be nil.
func (m *MemoryStore[S]) AdoptReplacementTx(ctx context.Context, _ Querier, parentID, id string, at time.Time) (bool, error) {
	return m.AdoptReplacement(ctx, parentID, id, at)
}

// PurgeRequests implements [RequestPurger].
func (m *MemoryStore[S]) PurgeRequests(ctx context.Context, before time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	for k := range m.requests {
		if m.requests[k].ExpiresAt.Before(before) {
			delete(m.requests, k)
		}
	}
	return nil
}

// Purge implements [Store.Purge].
func (m *MemoryStore[S]) Purge(ctx context.Context, before time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	for k := range m.requests {
		if m.requests[k].ExpiresAt.Before(before) {
			delete(m.requests, k)
		}
	}
	for k := range m.codes {
		if m.codes[k].ExpiresAt.Before(before) {
			delete(m.codes, k)
		}
	}
	// Refresh tokens that an open replacement was issued for.
	open := map[string]bool{}
	for k := range m.tokens {
		if t := m.tokens[k]; t.Kind == KindRefresh && t.ParentID != "" && t.UsedAt.IsZero() && !t.ExpiresAt.Before(before) {
			open[t.ParentID] = true
		}
	}
	for k := range m.tokens {
		if t := m.tokens[k]; t.ExpiresAt.Before(before) && (t.Repeats == 0 || !open[t.ID]) {
			delete(m.tokens, k)
		}
	}
	for k := range m.grants {
		if g := m.grants[k]; (!g.ExpiresAt.IsZero() && g.ExpiresAt.Before(before)) || (!g.RevokedAt.IsZero() && g.RevokedAt.Before(before)) {
			delete(m.grants, k)
		}
	}
	return nil
}

// PutClientTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) PutClientTx(ctx context.Context, _ Querier, c Client) error {
	return m.PutClient(ctx, c)
}

// ClientTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) ClientTx(ctx context.Context, _ Querier, id string) (Client, error) {
	return m.Client(ctx, id)
}

// CountUnusedClientsTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) CountUnusedClientsTx(ctx context.Context, _ Querier) (int, error) {
	return m.CountUnusedClients(ctx)
}

// EvictOldestUnusedTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) EvictOldestUnusedTx(ctx context.Context, _ Querier, n int) error {
	return m.EvictOldestUnused(ctx, n)
}

// RotateClientSecretTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) RotateClientSecretTx(ctx context.Context, _ Querier, id string, digest []byte, oldExpiresAt time.Time) error {
	return m.RotateClientSecret(ctx, id, digest, oldExpiresAt)
}

// MarkClientUsedTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) MarkClientUsedTx(ctx context.Context, _ Querier, id string, at time.Time) error {
	return m.MarkClientUsed(ctx, id, at)
}

// InsertClientTx implements [ManagedClientStore]; it ignores q, which may be
// nil.
func (m *MemoryStore[S]) InsertClientTx(ctx context.Context, _ Querier, c Client) error {
	return m.InsertClient(ctx, c)
}

// UpdateClientTx implements [ManagedClientStore]; it ignores q, which may be
// nil.
func (m *MemoryStore[S]) UpdateClientTx(ctx context.Context, _ Querier, c Client) error {
	return m.UpdateClient(ctx, c)
}

// DeleteClientTx implements [ManagedClientStore]; it ignores q, which may be
// nil.
func (m *MemoryStore[S]) DeleteClientTx(ctx context.Context, _ Querier, id string) error {
	return m.DeleteClient(ctx, id)
}

// RequestTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) RequestTx(ctx context.Context, _ Querier, digest []byte) (PendingRequest, error) {
	return m.Request(ctx, digest)
}

// TakeRequestTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) TakeRequestTx(ctx context.Context, _ Querier, digest []byte) (PendingRequest, error) {
	return m.TakeRequest(ctx, digest)
}

// PutCodeTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) PutCodeTx(ctx context.Context, _ Querier, digest []byte, c CodeRecord) error {
	return m.PutCode(ctx, digest, c)
}

// CodeTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) CodeTx(ctx context.Context, _ Querier, digest []byte) (CodeRecord, error) {
	return m.Code(ctx, digest)
}

// TakeCodeTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) TakeCodeTx(ctx context.Context, _ Querier, digest []byte, at time.Time) (CodeRecord, error) {
	return m.TakeCode(ctx, digest, at)
}

// PutGrantTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) PutGrantTx(ctx context.Context, _ Querier, g Grant[S]) error {
	return m.PutGrant(ctx, g)
}

// GrantTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) GrantTx(ctx context.Context, _ Querier, id string) (Grant[S], error) {
	return m.Grant(ctx, id)
}

// RevokeGrantTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) RevokeGrantTx(ctx context.Context, _ Querier, id string, at time.Time) error {
	return m.RevokeGrant(ctx, id, at)
}

// PutTokenTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) PutTokenTx(ctx context.Context, _ Querier, digest []byte, t TokenRecord) error {
	return m.PutToken(ctx, digest, t)
}

// TokenByDigestTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) TokenByDigestTx(ctx context.Context, _ Querier, digest []byte) (TokenRecord, error) {
	return m.TokenByDigest(ctx, digest)
}

// MarkRefreshUsedTx implements [TxStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) MarkRefreshUsedTx(ctx context.Context, _ Querier, id string, at time.Time) (bool, error) {
	return m.MarkRefreshUsed(ctx, id, at)
}

// FindGrants implements [GrantStore.FindGrants].
func (m *MemoryStore[S]) FindGrants(ctx context.Context, f GrantFilter) ([]Grant[S], error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	f = f.normalized()
	newest := func(a, b Grant[S]) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	}
	before := Grant[S]{CreatedAt: f.Before.At, ID: f.Before.ID}
	var out []Grant[S]
	for _, g := range m.grants {
		if (f.UserID != "" && g.UserID != f.UserID) || (f.ClientID != "" && g.ClientID != f.ClientID) ||
			(!f.ActiveAt.IsZero() && !g.Active(f.ActiveAt)) || (!f.Before.IsZero() && newest(g, before) <= 0) {
			continue
		}
		out = append(out, cloneGrant(g))
	}
	slices.SortFunc(out, newest)
	return out[:min(len(out), f.Limit)], nil
}

// RevokeGrants implements [GrantStore.RevokeGrants].
func (m *MemoryStore[S]) RevokeGrants(ctx context.Context, sel GrantSelector, reason string, at time.Time) ([]GrantRef, error) {
	if err := sel.check(); err != nil {
		return nil, err
	}
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	var out []GrantRef
	for id, g := range m.grants {
		if (sel.GrantID != "" && g.ID != sel.GrantID) || (sel.UserID != "" && g.UserID != sel.UserID) ||
			(sel.ClientID != "" && g.ClientID != sel.ClientID) || !g.RevokedAt.IsZero() {
			continue
		}
		g.RevokedAt, g.RevokeReason = at, reason
		m.grants[id] = g
		out = append(out, GrantRef{ID: g.ID, UserID: g.UserID, ClientID: g.ClientID})
	}
	slices.SortFunc(out, func(a, b GrantRef) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// TouchGrant implements [GrantStore.TouchGrant].
func (m *MemoryStore[S]) TouchGrant(ctx context.Context, id string, at time.Time) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return notFound("grant")
	}
	g.LastUsedAt = at
	m.grants[id] = g
	return nil
}

// RevokeGrantsTx implements [GrantStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) RevokeGrantsTx(ctx context.Context, _ Querier, sel GrantSelector, reason string, at time.Time) ([]GrantRef, error) {
	return m.RevokeGrants(ctx, sel, reason, at)
}

// TouchGrantTx implements [GrantStore]; it ignores q, which may be nil.
func (m *MemoryStore[S]) TouchGrantTx(ctx context.Context, _ Querier, id string, at time.Time) error {
	return m.TouchGrant(ctx, id, at)
}

var (
	_ TxStore[struct{}]    = (*MemoryStore[struct{}])(nil)
	_ GrantStore[struct{}] = (*MemoryStore[struct{}])(nil)
	_ ManagedClientStore   = (*MemoryStore[struct{}])(nil)
	_ RefreshRepeatStore   = (*MemoryStore[struct{}])(nil)
)
