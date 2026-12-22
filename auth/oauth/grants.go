package oauth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// NoExpiry used as [Decision.GrantTTL] or [TTLs.Grant] makes a grant with no end
// date: its ExpiresAt is zero and it lasts until it is revoked. It needs a
// store that implements [GrantStore]. Access and refresh tokens keep their
// TTLs, so a client that stops refreshing is left with an unusable grant; see
// [Grant.LastUsedAt].
const NoExpiry time.Duration = -1

// Values of [Grant.RevokeReason] the server sets. Applications may pass their
// own to [Server.RevokeGrants].
const (
	// RevokedByUser is set by [Server.RevokeGrant].
	RevokedByUser = "user"
	// RevokedByClient is set by the revocation endpoint.
	RevokedByClient = "client"
	// RevokedCodeReuse is set when an authorization code is presented twice.
	RevokedCodeReuse = "code_reuse"
	// RevokedTokenReuse is set when a rotated refresh token is presented.
	RevokedTokenReuse = "refresh_reuse"
	// RevokedClientDeleted is for grants of a deleted client. The server has
	// no method that deletes a client; use it when your application does.
	RevokedClientDeleted = "client_deleted"
)

// Limits of [GrantFilter.Limit].
const (
	defaultGrantLimit = 100
	maxGrantLimit     = 1000
)

// ErrScopeChoice means a [Decision] chose scopes that were not requested, or
// none of the scopes of a request that had some. The request stays pending.
var ErrScopeChoice = errors.New("oauth: invalid scope choice")

// ScopeChoice says which of the requested scopes a [Decision] grants. The
// zero value grants every requested scope; [OnlyScopes] limits them. It is
// immutable and safe for concurrent use.
type ScopeChoice struct {
	limited bool
	// names holds each chosen name followed by a NUL byte, which keeps
	// ScopeChoice, and so Decision, comparable.
	names string
}

// OnlyScopes grants only the named scopes, which must all have been
// requested. With no names it grants none, never all: it is valid only for a
// request without scopes. Choosing nothing from a request that has scopes, or
// a name that was not requested, makes the decision fail with
// [ErrScopeChoice].
func OnlyScopes(names ...string) ScopeChoice {
	var b strings.Builder
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte(0)
	}
	return ScopeChoice{limited: true, names: b.String()}
}

// apply returns the scopes to grant of the requested ones.
func (c ScopeChoice) apply(requested []string) ([]string, error) {
	if !c.limited {
		return requested, nil
	}
	// The last element is what follows the final terminator.
	chosen := strings.Split(c.names, "\x00")
	chosen = chosen[:len(chosen)-1]
	for _, n := range chosen {
		if !slices.Contains(requested, n) {
			return nil, fmt.Errorf("%w: scope %q was not requested", ErrScopeChoice, n)
		}
	}
	var out []string
	for _, r := range requested {
		if slices.Contains(chosen, r) {
			out = append(out, r)
		}
	}
	if len(out) == 0 && len(requested) > 0 {
		return nil, fmt.Errorf("%w: no requested scope chosen", ErrScopeChoice)
	}
	return out, nil
}

// Cursor is a position in the list of [Server.FindGrants]: the CreatedAt and
// ID of the last grant seen. The zero value is the start of the list.
type Cursor struct {
	At time.Time
	ID string
}

// IsZero reports whether the cursor is the start of the list.
func (c Cursor) IsZero() bool { return c.At.IsZero() && c.ID == "" }

// GrantFilter selects grants. Set fields are ANDed; the zero value selects
// every grant.
type GrantFilter struct {
	// UserID and ClientID, when set, must match.
	UserID   string
	ClientID string
	// ActiveAt, when set, leaves only grants that are not revoked and have
	// not ended at this time. Zero includes ended and revoked ones.
	ActiveAt time.Time
	// Before returns only grants after this position in the newest-first
	// order: created before Before.At, or at it with a smaller ID. To page,
	// set it to the CreatedAt and ID of the last grant of the previous page.
	Before Cursor
	// Limit is the most grants to return: 100 when zero or negative, at
	// most 1000.
	Limit int
}

// normalized applies the default and the maximum of Limit.
func (f GrantFilter) normalized() GrantFilter {
	if f.Limit <= 0 {
		f.Limit = defaultGrantLimit
	}
	f.Limit = min(f.Limit, maxGrantLimit)
	return f
}

// GrantSelector names the grants to revoke. Set fields are ANDed. A selector
// with no field set is refused, so that it can never mean every grant.
type GrantSelector struct {
	GrantID  string
	UserID   string
	ClientID string
}

// check refuses an empty selector.
func (s GrantSelector) check() error {
	if s == (GrantSelector{}) {
		return fmt.Errorf("%w: empty grant selector", ErrInvalidOption)
	}
	return nil
}

// GrantRef identifies a revoked grant.
type GrantRef struct {
	ID       string
	UserID   string
	ClientID string
}

// GrantStore is an optional interface of a [Store] for grant administration,
// narrowed refreshes, grants without an end date and per-client scope limits.
// [MemoryStore] implements it; package oauthtest checks an implementation.
//
// Implementing it promises that the store keeps [Client.Scopes],
// [Grant.LastUsedAt], [Grant.RevokeReason] and [TokenRecord.Scope], and that
// [Store.Purge] keeps grants with a zero ExpiresAt unless they were revoked
// before the given time. Every method must be safe for concurrent use.
//
// The Tx forms have the semantics of the plain ones in the caller's
// transaction, under the rules of [TxStore]. A store that does not implement
// TxStore returns [ErrTxUnsupported] from them.
type GrantStore[S any] interface {
	// FindGrants returns the grants f selects, newest first (CreatedAt,
	// then ID, both descending), after f.Before and at most f.Limit of them
	// (100 when zero or negative, at most 1000).
	FindGrants(ctx context.Context, f GrantFilter) ([]Grant[S], error)
	// RevokeGrants atomically sets RevokedAt to at and RevokeReason to
	// reason on the selected grants that are not revoked yet, and returns
	// them. Revoked grants keep their first time and reason and are not
	// returned. An empty selector is an error wrapping [ErrInvalidOption]
	// and revokes nothing; selecting no grant is not an error.
	RevokeGrants(ctx context.Context, sel GrantSelector, reason string, at time.Time) ([]GrantRef, error)
	// RevokeGrantsTx is RevokeGrants in the caller's transaction.
	RevokeGrantsTx(ctx context.Context, q Querier, sel GrantSelector, reason string, at time.Time) ([]GrantRef, error)
	// TouchGrant sets only LastUsedAt of the grant to at. It returns an
	// error wrapping [ErrNotFound] for an unknown ID.
	TouchGrant(ctx context.Context, id string, at time.Time) error
	// TouchGrantTx is TouchGrant in the caller's transaction.
	TouchGrantTx(ctx context.Context, q Querier, id string, at time.Time) error
}

// grantWriter is the part of a [GrantStore] a change goes through.
type grantWriter interface {
	RevokeGrants(ctx context.Context, sel GrantSelector, reason string, at time.Time) ([]GrantRef, error)
	TouchGrant(ctx context.Context, id string, at time.Time) error
}

// grantTxView is a [GrantStore] bound to one transaction.
type grantTxView[S any] struct {
	st GrantStore[S]
	q  Querier
}

// RevokeGrants calls RevokeGrantsTx.
func (v grantTxView[S]) RevokeGrants(ctx context.Context, sel GrantSelector, reason string, at time.Time) ([]GrantRef, error) {
	return v.st.RevokeGrantsTx(ctx, v.q, sel, reason, at)
}

// TouchGrant calls TouchGrantTx.
func (v grantTxView[S]) TouchGrant(ctx context.Context, id string, at time.Time) error {
	return v.st.TouchGrantTx(ctx, v.q, id, at)
}

// errNoGrantStore is returned by the administration methods.
func errNoGrantStore(op string) error {
	return fmt.Errorf("oauth: %s: the store does not implement GrantStore: %w", op, errors.ErrUnsupported)
}

// FindGrants returns grants of any user, newest first, for administration;
// for the signed-in user's own page use [Server.Grants], or set f.UserID from
// the session. The application authorizes the caller.
//
// It returns an error wrapping [errors.ErrUnsupported] when the store does not
// implement [GrantStore], and store errors wrapped.
func (s *Server[S]) FindGrants(ctx context.Context, f GrantFilter) ([]Grant[S], error) {
	gs, ok := s.st.(GrantStore[S])
	if !ok {
		return nil, errNoGrantStore("find grants")
	}
	out, err := gs.FindGrants(ctx, f.normalized())
	if err != nil {
		return nil, fmt.Errorf("oauth: find grants: %w", err)
	}
	return out, nil
}

// RevokeGrants revokes every grant sel selects, with its tokens, records
// reason on each and returns how many this call revoked. Each of those gets
// one [EventRevoked] with the reason; grants that were already revoked keep
// their reason and are neither counted nor reported. For all grants of a user:
//
//	n, err := srv.RevokeGrants(ctx, oauth.GrantSelector{UserID: id}, "account_closed")
//
// The application authorizes the caller. It returns an error wrapping
// [ErrInvalidOption] for an empty selector, one wrapping
// [errors.ErrUnsupported] when the store does not implement [GrantStore], and
// store errors wrapped. With [WithTransactor] it runs in one transaction.
func (s *Server[S]) RevokeGrants(ctx context.Context, sel GrantSelector, reason string) (int, error) {
	if err := s.checkRevokeGrants(sel); err != nil {
		return 0, err
	}
	var n int
	err := s.atomically(ctx, "oauth.revoke_grants", func(c change[S]) (err error) {
		n, err = c.revokeGrants(ctx, sel, reason)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// RevokeGrantsTx is [Server.RevokeGrants] in the caller's transaction. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore], and
// the errors of RevokeGrants; on an error roll the transaction back.
func (s *Server[S]) RevokeGrantsTx(ctx context.Context, q TxQuerier, sel GrantSelector, reason string) (int, error) {
	c, err := s.within(q)
	if err != nil {
		return 0, err
	}
	if err := s.checkRevokeGrants(sel); err != nil {
		return 0, err
	}
	return c.revokeGrants(ctx, sel, reason)
}

func (s *Server[S]) checkRevokeGrants(sel GrantSelector) error {
	if _, ok := s.st.(GrantStore[S]); !ok {
		return errNoGrantStore("revoke grants")
	}
	if err := sel.check(); err != nil {
		return fmt.Errorf("oauth: revoke grants: %w", err)
	}
	return nil
}

func (c change[S]) revokeGrants(ctx context.Context, sel GrantSelector, reason string) (int, error) {
	refs, err := c.grants.RevokeGrants(ctx, sel, reason, c.s.now())
	if err != nil {
		return 0, fmt.Errorf("oauth: revoke grants: %w", err)
	}
	for _, r := range refs {
		if err := c.changed(ctx, Event{Type: EventRevoked, ClientID: r.ClientID, UserID: r.UserID, GrantID: r.ID, Reason: reason}); err != nil {
			return 0, fmt.Errorf("oauth: revoke grants: %w", err)
		}
	}
	return len(refs), nil
}

// revokeOne revokes one grant, recording reason when the store keeps it. A
// grant that is gone is reported as the store reports it. With a [GrantStore]
// the result is false when this call revoked nothing; a plain [Store] cannot
// tell, so it is true and the caller checks the grant it read.
func (c change[S]) revokeOne(ctx context.Context, id, reason string) (bool, error) {
	if c.grants == nil || id == "" {
		err := c.st.RevokeGrant(ctx, id, c.s.now())
		return err == nil, err
	}
	refs, err := c.grants.RevokeGrants(ctx, GrantSelector{GrantID: id}, reason, c.s.now())
	return len(refs) > 0, err
}

// touch records the use of a grant at code exchange and refresh. As in
// markClientUsed, a failure outside a transaction is ignored: the tokens are
// already valid.
func (c change[S]) touch(ctx context.Context, id string) error {
	if c.grants == nil {
		return nil
	}
	err := c.grants.TouchGrant(ctx, id, c.s.now())
	if c.inTx && err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// maxUseClaims bounds the memory of [useGuard].
const maxUseClaims = 10000

// useGuard lets this process record the use of a grant at most once per
// interval, however many requests arrive at once and also while the store
// fails to write.
type useGuard struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// claim reports whether the caller is to record the use of id at now.
func (u *useGuard) claim(id string, now time.Time, every time.Duration) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if t, ok := u.last[id]; ok && now.Sub(t) < every {
		return false
	}
	if len(u.last) >= maxUseClaims {
		for k, t := range u.last {
			if now.Sub(t) >= every {
				delete(u.last, k)
			}
		}
		if len(u.last) >= maxUseClaims {
			clear(u.last)
		}
	}
	if u.last == nil {
		u.last = map[string]time.Time{}
	}
	u.last[id] = now
	return true
}

// recordUse is the [WithLastUse] part of [Server.Authenticate]. A failed
// write does not fail the request.
func (s *Server[S]) recordUse(ctx context.Context, g *Grant[S], now time.Time) {
	every := s.cfg.lastUse
	if every <= 0 || now.Sub(g.LastUsedAt) < every || !s.uses.claim(g.ID, now, every) {
		return
	}
	gs, ok := s.st.(GrantStore[S])
	if ok && gs.TouchGrant(ctx, g.ID, now) == nil {
		g.LastUsedAt = now
	}
}
