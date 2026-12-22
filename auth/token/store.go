package token

import (
	"context"
	"database/sql"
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
	// audit events and revocation requests. The Manager's default is
	// "tok_" and a lowercase ULID (see [WithIDFunc]).
	ID string
	// Name is a label chosen by the owner, such as "ci deploy".
	Name string
	// OwnerID is the user, service or account the token acts for.
	OwnerID string
	// ParentID is the ID of the token this one was issued under, or "".
	// Revoking a token revokes its descendants.
	ParentID string
	// Purpose labels what the token is for, such as "email-verify". It
	// is empty for ordinary tokens. A record with a purpose and no digest
	// is a secretless token (see [Manager.IssuePurpose]).
	Purpose string
	// PublicID is the public identifier inside the token, for a manager
	// whose format comes from [NewPublicIDFormat]. It is not a secret.
	// Empty for other formats and for secretless tokens.
	PublicID string
	// Hint is the last characters of the raw token (see [Hint]). Empty
	// for secretless tokens.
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
	// Purpose, when set, selects the records with this purpose.
	Purpose string
	// IncludeRevoked also selects revoked records.
	IncludeRevoked bool
}

// matches applies a Filter to the fields it looks at.
func matches(f Filter, owner, parent, purpose string, revoked bool) bool {
	return (f.OwnerID == "" || f.OwnerID == owner) &&
		(f.Purpose == "" || f.Purpose == purpose) &&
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
	// [ErrDuplicate] when r.ID or a non-empty digest is already stored
	// (see [PublicIDStore] for public identifiers).
	// An empty digest stores a secretless record: nothing is indexed, so
	// [Store.ByDigest] never returns it and any number may be stored.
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

// PublicIDStore is a [Store] that keeps [Record.PublicID] and can look a
// record up by it. It is optional, and required by a [Manager] whose format
// comes from [NewPublicIDFormat] and by [Manager.FindByPublicID].
// [MemoryStore] implements it.
//
// A store that implements it must save PublicID in Insert (and InsertTx),
// return it from every method that returns records, and make Insert return
// an error wrapping [ErrDuplicate] when a non-empty PublicID is already
// stored (in SQL a unique index that ignores NULL). Any number of records
// may have an empty PublicID.
type PublicIDStore[S any] interface {
	Store[S]
	// ByPublicID returns the record with this public identifier, revoked
	// or not, or an error wrapping [ErrNotFound]. An empty identifier is
	// never found.
	ByPublicID(ctx context.Context, publicID string) (Record[S], error)
}

// Updater is a [Store] that can change a record's name and expiry in
// place. It is optional: a store without it still works with every other
// [Manager] method, and [Manager.Rename] and [Manager.SetExpiry] return
// [ErrUpdateUnsupported]. [MemoryStore] implements it.
type Updater[S any] interface {
	Store[S]
	// Update reads the record with this ID and calls fn with a copy of it.
	// If fn returns nil, the store saves the Name and ExpiresAt that fn
	// left in the copy and ignores any other change; if fn returns an
	// error, nothing is written and Update returns an error wrapping it
	// ([errors.Is] must still match). Read, fn and write form one atomic
	// step: no other write to the record may fall between them (an SQL
	// store reads the row with a lock). fn runs while the store may hold a
	// lock, so it must not call the store. An unknown ID returns an error
	// wrapping [ErrNotFound] and does not call fn. Revoked records are
	// passed to fn too; the manager decides whether to refuse them.
	Update(ctx context.Context, id string, fn func(*Record[S]) error) error
}

// TxUpdater is an [Updater] that can also update through the caller's
// transaction. It is needed by [Manager.RenameTx] and
// [Manager.SetExpiryTx], together with [TxStore].
type TxUpdater[S any] interface {
	Updater[S]
	// UpdateTx is [Updater.Update] in the transaction q.
	UpdateTx(ctx context.Context, q Querier, id string, fn func(*Record[S]) error) error
}

// RevokeReporter is a [Store] that can say whether a revocation changed
// anything. It is optional: a store without it still works with every other
// [Manager] method, and [Manager.RevokeReport] returns
// [ErrRevokeReportUnsupported]. [MemoryStore] implements it.
//
// A store that wraps another and overrides Revoke must override
// RevokeReport too.
type RevokeReporter[S any] interface {
	Store[S]
	// RevokeReport is [Store.Revoke] that also returns whether it set
	// RevokedAt on at least one record: the one with this ID or a
	// descendant. The answer must come from the write itself (in SQL the
	// affected row count), not from an earlier read, so that of concurrent
	// calls over the same records only one gets true. It returns false with
	// every error, including one wrapping [ErrNotFound] for an unknown ID.
	RevokeReport(ctx context.Context, id string, at time.Time) (bool, error)
}

// TxRevokeReporter is a [RevokeReporter] that can also revoke through the
// caller's transaction. It is needed by [Manager.RevokeReportTx], together
// with [TxStore].
type TxRevokeReporter[S any] interface {
	RevokeReporter[S]
	// RevokeReportTx is [RevokeReporter.RevokeReport] in the transaction q.
	RevokeReportTx(ctx context.Context, q Querier, id string, at time.Time) (bool, error)
}

// Querier is the part of *sql.DB, *sql.Tx and *sql.Conn that a store needs
// to write in the caller's transaction. A store never begins, commits or
// rolls back a transaction on it and never keeps it after a call returns.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxStore is a [Store] that can also read and write through the caller's
// transaction. The Tx methods mirror the plain ones with the same
// contract, using q for the duration of the call. [MemoryStore]
// implements it and ignores q (which may be nil); an SQL store uses q for
// every statement. Use it through [Manager.IssueTx], [Manager.RevokeTx]
// and the other Tx methods of the manager.
type TxStore[S any] interface {
	Store[S]
	// InsertTx is [Store.Insert] in the transaction q.
	InsertTx(ctx context.Context, q Querier, r Record[S], digest []byte) error
	// GetTx is [Store.Get] in the transaction q, seeing its uncommitted writes.
	GetTx(ctx context.Context, q Querier, id string) (Record[S], error)
	// ListTx is [Store.List] in the transaction q, seeing its uncommitted writes.
	ListTx(ctx context.Context, q Querier, f Filter) ([]Record[S], error)
	// RevokeTx is [Store.Revoke] in the transaction q.
	RevokeTx(ctx context.Context, q Querier, id string, at time.Time) error
}
