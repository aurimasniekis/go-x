package token

import (
	"context"
	"net/netip"
	"slices"
	"time"
)

// Record is what a [Store] keeps about one token. It never holds the raw
// token; the store indexes the token's digest beside it.
//
// S is the application's scope type: roles, permissions, a resource
// pattern, or struct{} when every token grants the same. Scope must be
// a value the store can persist and compare; it is copied as a Go value
// (shallowly).
type Record[S any] struct {
	// ID identifies the record. It is not secret and appears in lists,
	// audit events and revocation requests.
	ID string
	// Name is a label chosen by the owner, such as "ci deploy".
	Name string
	// OwnerID is the user, service or account the token acts for.
	OwnerID string
	// ParentID is the ID of the token this one was issued under, or "".
	// Revoking a token revokes its descendants.
	ParentID string
	// Hint is the last characters of the raw token (see [Hint]).
	Hint string
	// Scope is what the token grants, in the application's terms.
	Scope S
	// CIDRs restricts the source addresses the token works from. Empty
	// means any address.
	CIDRs []netip.Prefix
	// CreatedAt is when the token was issued.
	CreatedAt time.Time
	// ExpiresAt is when the token stops working. The zero time means the
	// token never expires.
	ExpiresAt time.Time
	// LastUsedAt is when the token last authenticated, recorded at most
	// once per touch interval (see [WithTouchEvery]). Zero if never used.
	LastUsedAt time.Time
	// LastUsedIP is the source address of that use, if known.
	LastUsedIP netip.Addr
	// RevokedAt is when the token was revoked, or zero.
	RevokedAt time.Time
}

// Expired reports whether the record has an expiry at or before at.
func (r Record[S]) Expired(at time.Time) bool {
	return !r.ExpiresAt.IsZero() && !at.Before(r.ExpiresAt)
}

// Revoked reports whether the record has been revoked.
func (r Record[S]) Revoked() bool { return !r.RevokedAt.IsZero() }

// Active reports whether the token works at time at: it is neither
// revoked nor expired. Source CIDRs and the owner check are not
// considered.
func (r Record[S]) Active(at time.Time) bool { return !r.Revoked() && !r.Expired(at) }

// AllowsAddr reports whether a request from addr may use the token: the
// record has no CIDRs, or addr is valid and inside one of them.
// IPv4-mapped IPv6 addresses are treated as IPv4.
func (r Record[S]) AllowsAddr(addr netip.Addr) bool {
	if len(r.CIDRs) == 0 {
		return true
	}
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	return slices.ContainsFunc(r.CIDRs, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// Filter selects records for [Store.List]. The zero Filter selects every
// record that is not revoked. Expired records are included: filter them
// with [Record.Active] when needed.
type Filter struct {
	// OwnerID, when set, selects the records of this owner.
	OwnerID string
	// ParentID, when set, selects the direct children of this token.
	ParentID string
	// IncludeRevoked also selects revoked records.
	IncludeRevoked bool
}

// matches applies a Filter to the fields it looks at.
func matches(f Filter, owner, parent string, revoked bool) bool {
	return (f.OwnerID == "" || f.OwnerID == owner) &&
		(f.ParentID == "" || f.ParentID == parent) &&
		(f.IncludeRevoked || !revoked)
}

// Store persists token records indexed by ID and by digest. Applications
// implement it over their database; [MemoryStore] is an in-memory
// implementation for tests and small tools, and package tokentest checks
// any implementation against the contract below.
//
// Implementations must be safe for concurrent use. Times must round-trip
// to at least one-second precision (stores may truncate finer parts);
// the zero time and the zero netip.Addr must round-trip as "unset" (for
// example NULL).
type Store[S any] interface {
	// Insert stores r with its lookup digest. It returns an error wrapping
	// [ErrDuplicate] when r.ID or digest is already stored.
	Insert(ctx context.Context, r Record[S], digest []byte) error
	// Get returns the record with this ID, revoked or not, or an error
	// wrapping [ErrNotFound].
	Get(ctx context.Context, id string) (Record[S], error)
	// ByDigest returns the record stored with this digest, revoked or
	// not, or an error wrapping [ErrNotFound].
	ByDigest(ctx context.Context, digest []byte) (Record[S], error)
	// Touch sets LastUsedAt to at and LastUsedIP to ip, but only when the
	// stored LastUsedAt is zero or before ifBefore; otherwise it does
	// nothing and returns nil. This keeps concurrent requests from
	// writing more than once per interval. It returns an error wrapping
	// [ErrNotFound] for an unknown ID.
	Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, ifBefore time.Time) error
	// Revoke sets RevokedAt to at on the record and on all of its
	// descendants (children, their children, ...) that are not revoked
	// yet. Records already revoked keep their original RevokedAt, so
	// revoking twice is not an error, but the walk continues through
	// them: revoking a revoked record still revokes its unrevoked
	// descendants. It returns an error wrapping
	// [ErrNotFound] for an unknown ID.
	Revoke(ctx context.Context, id string, at time.Time) error
	// List returns the records f selects, ordered by CreatedAt and then
	// ID, oldest first.
	List(ctx context.Context, f Filter) ([]Record[S], error)
}
