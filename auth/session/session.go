package session

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"time"
)

// Session is one signed-in browser session as the [Manager] and a
// [Store] see it. It never holds the session token or its digest.
//
// Times are what the manager's clock said; stores must return them
// unchanged (a store may round them to microseconds). A zero time means
// "never" for MFAAt and RevokedAt.
type Session struct {
	// ID identifies the session to its owner, for listing and revoking
	// it from another device. It is not secret and cannot be used to
	// sign in. The default is "ses_" and a lowercase ULID (see [WithIDFunc]).
	ID string
	// UserID is the account the session belongs to. Never empty.
	UserID string
	// Method is how the user signed in, such as "password" or "oidc".
	// The manager stores it and does not interpret it.
	Method string
	// Provider names the identity provider for federated sign-in, such
	// as an OIDC issuer. Empty otherwise.
	Provider string
	// Scope is an optional revocation scope chosen by the application,
	// such as a link ID or a signing-key generation, so that all the
	// sessions of one scope can be revoked at once ([Manager.RevokeScope])
	// and their streams signaled. Stores that implement [ScopeStore]
	// keep it and may index it. Empty means none.
	Scope string
	// AuthAt is when the user last proved a primary credential in this
	// session: at creation, at a rotation with
	// [RotateInput.Reauthenticated] or at a
	// [Manager.Reauthenticate].
	AuthAt time.Time
	// MFAAt is when the user last passed a second factor in this session,
	// or zero if never.
	MFAAt time.Time
	// Limited marks a session that is waiting for a second factor (or
	// for enrollment in one). The manager keeps it alive like any other
	// session, but [Manager.RequireRecent] refuses it; handlers must only
	// let it reach the second-factor pages. A rotation with
	// [RotateInput.MFA] clears it.
	Limited bool
	// CreatedAt is when the session was created or rotated into being.
	CreatedAt time.Time
	// LastSeenAt is when the session was last used, written at most
	// once per touch interval (see [WithTouchEvery]). The idle timeout
	// counts from it.
	LastSeenAt time.Time
	// ExpiresAt is the end of the absolute lifetime. The session is
	// refused from this instant on, however active it is.
	ExpiresAt time.Time
	// IP is the client address at creation or the last rotation, as the
	// application passed it.
	IP string
	// UserAgent is the client's User-Agent at creation or the last
	// rotation, cut to [MaxUserAgentLen] bytes.
	UserAgent string
	// Data holds small application values, such as a tenant or a
	// language. It is not encrypted; never put secrets in it. LogValue
	// leaves it out of log output.
	Data map[string]string
	// RevokedAt is when the session was revoked, or zero.
	RevokedAt time.Time
	// RevokeReason says why the session was revoked, such as
	// [ReasonLogout] or [ReasonRotated].
	RevokeReason string

	// csrf is the per-session CSRF secret, set by the manager on
	// sessions it returned from the store. Session.Format and
	// Session.LogValue never show it.
	csrf []byte
	// gen is the [Revocations] generation read before the session was
	// looked up, for [Manager.Watch].
	gen uint64
}

// plainSession has the fields of [Session] and none of its methods, so
// formatting it does not call [Session.Format] again.
type plainSession Session

// Format implements [fmt.Formatter]. It prints like the struct would,
// except that the CSRF secret is left out, so that "%v", "%+v" and
// "%#v" never show it.
func (s Session) Format(f fmt.State, verb rune) {
	s.csrf, s.gen = nil, 0
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), plainSession(s))
}

// LogValue implements [slog.LogValuer]. It reports every field except
// the CSRF secret.
func (s Session) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("id", s.ID),
		slog.String("user_id", s.UserID),
		slog.String("method", s.Method),
		slog.String("provider", s.Provider),
		slog.String("scope", s.Scope),
		slog.Time("auth_at", s.AuthAt),
		slog.Time("mfa_at", s.MFAAt),
		slog.Bool("limited", s.Limited),
		slog.Time("created_at", s.CreatedAt),
		slog.Time("last_seen_at", s.LastSeenAt),
		slog.Time("expires_at", s.ExpiresAt),
		slog.String("ip", s.IP),
		slog.String("user_agent", s.UserAgent),
		slog.Time("revoked_at", s.RevokedAt),
		slog.String("revoke_reason", s.RevokeReason),
	}
	return slog.GroupValue(attrs...)
}

// Clone returns a deep copy of s: changing the copy's Data does not
// change s.
func (s Session) Clone() Session {
	s.Data = maps.Clone(s.Data)
	return s
}

// Revoke reasons the manager uses. Applications may store their own.
const (
	// ReasonLogout is the default reason of [Manager.Revoke].
	ReasonLogout = "logout"
	// ReasonRotated marks a session replaced by [Manager.Rotate].
	// [Manager.Middleware] does not clear the cookie of such a session.
	ReasonRotated = "rotated"
)

// MaxUserAgentLen is the longest User-Agent a session keeps, in bytes.
// Longer values are cut at a UTF-8 character boundary.
const MaxUserAgentLen = 256

// CreateInput describes a new session for [Manager.Create].
type CreateInput struct {
	// UserID is the signed-in account. Required.
	UserID string
	// Method and Provider are stored as given (see [Session.Method]).
	Method   string
	Provider string
	// Scope is stored as given (see [Session.Scope]).
	Scope string
	// MFA records that the user also passed a second factor while
	// signing in: MFAAt is set to the creation time.
	MFA bool
	// Limited creates a session that still waits for a second factor
	// (see [Session.Limited]).
	Limited bool
	// IP and UserAgent describe the client.
	IP        string
	UserAgent string
	// Data is copied into the session.
	Data map[string]string
}

// RotateInput describes what changes when [Manager.Rotate] replaces a
// session. Zero fields keep the old session's values.
type RotateInput struct {
	// Reauthenticated records that the user just proved a primary
	// credential again: AuthAt is set to now and the absolute lifetime
	// starts again.
	Reauthenticated bool
	// MFA records that the user just passed a second factor: MFAAt is
	// set to now and Limited is cleared.
	MFA bool
	// Method and Provider replace the old values when not empty.
	Method   string
	Provider string
	// Scope replaces the old value when not empty.
	Scope string
	// IP and UserAgent replace the old values when not empty.
	IP        string
	UserAgent string
	// Data replaces the old values when not nil.
	Data map[string]string
}

// Store keeps sessions. Applications implement it over their database;
// [MemoryStore] is an implementation for tests and single-process use,
// and the sessiontest package checks an implementation against this
// contract.
//
// Digests are opaque byte strings of at most 64 bytes, unique per
// session; index them. CSRF secrets are 32 random bytes; store them as
// they are, next to the session. Every method must be safe for
// concurrent use and must honor ctx.
//
// A call must see what calls that returned before it began have written,
// on every instance of the application: never read or revoke on a
// lagging replica. [Manager.Rotate] and [Manager.RevokeUser] rely on it
// and on the atomic update of Revoke.
type Store interface {
	// Create stores a new session with its token digest and CSRF secret.
	// It returns an error wrapping [ErrDuplicate] when the digest or the
	// session ID is already stored.
	Create(ctx context.Context, s Session, digest, csrfSecret []byte) error
	// ByDigest returns the session stored under digest and its CSRF
	// secret, revoked or not. It returns an error wrapping [ErrNotFound]
	// when there is none.
	ByDigest(ctx context.Context, digest []byte) (Session, []byte, error)
	// Touch sets the session's LastSeenAt to at, unless it is already
	// later. It returns an error wrapping [ErrNotFound] when no session
	// has the digest.
	Touch(ctx context.Context, digest []byte, at time.Time) error
	// Revoke sets RevokedAt and RevokeReason of the session stored under
	// digest, as one atomic conditional update (SQL: WHERE revoked_at IS
	// NULL). A session already revoked keeps its first revocation and
	// Revoke returns an error wrapping [ErrRevoked], so that exactly one
	// of several concurrent calls succeeds. It returns an error wrapping
	// [ErrNotFound] when no session has the digest.
	Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error
	// RevokeID revokes the session with the given ID if it belongs to
	// userID, as Revoke does, except that a session already revoked is
	// not an error: it keeps its first revocation and RevokeID returns
	// nil. It returns an error wrapping [ErrNotFound] when userID has no
	// session with that ID.
	RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error
	// RevokeUser revokes every session of userID that is not revoked
	// yet, except the one whose ID is exceptID (none when empty), and
	// returns how many it revoked.
	RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error)
	// List returns the sessions of userID that are not revoked, expired
	// ones included, ordered by CreatedAt and then ID.
	List(ctx context.Context, userID string) ([]Session, error)
	// Purge deletes every session that is revoked, whose ExpiresAt is
	// not after expiredBefore, or whose LastSeenAt is not after
	// idleBefore, and returns how many it deleted.
	Purge(ctx context.Context, expiredBefore, idleBefore time.Time) (int64, error)
}

// ScopeStore is a [Store] that can revoke every session of a
// [Session.Scope]. It is optional: without it [Manager.RevokeScope]
// returns [ErrScopeUnsupported]. Stores keep Scope with the session and
// should index it. [MemoryStore] implements it.
type ScopeStore interface {
	Store
	// RevokeScope revokes every session of scope that is not revoked
	// yet, as [Store.RevokeUser] does for a user, and returns how many
	// it revoked. scope is never empty when the manager calls it; a
	// store given an empty scope must return an error wrapping
	// [ErrInvalidInput] rather than revoke every unscoped session.
	RevokeScope(ctx context.Context, scope, reason string, at time.Time) (int64, error)
}

// ReportStore is a [Store] that can say whether revoking by ID revoked
// anything. It is optional: without it [Manager.RevokeIDReport] returns
// [ErrReportUnsupported]. [MemoryStore] implements it.
type ReportStore interface {
	Store
	// RevokeIDReport is [Store.RevokeID] that also reports whether this
	// call revoked the session, as one atomic conditional update (SQL:
	// WHERE revoked_at IS NULL, then the number of rows changed). It
	// returns false and nil when the session was already revoked, and an
	// error wrapping [ErrNotFound] when userID has no session with that
	// ID. Exactly one of several concurrent calls gets true.
	RevokeIDReport(ctx context.Context, userID, id, reason string, at time.Time) (bool, error)
}

// ReportTxStore is a [ReportStore] that can also write inside the
// caller's SQL transaction, for [Manager.RevokeIDReportTx]. It is
// optional. [MemoryStore] implements it and ignores q.
type ReportTxStore interface {
	ReportStore
	TxStore
	// RevokeIDReportTx is [ReportStore.RevokeIDReport] in the caller's
	// transaction, under the rules of [TxStore].
	RevokeIDReportTx(ctx context.Context, q Querier, userID, id, reason string, at time.Time) (bool, error)
}

// ctxKey is the context key of the session put there by the middleware.
type ctxKey struct{}

// NewContext returns a copy of ctx carrying s. [Manager.Middleware]
// uses it; tests of handlers can too.
func NewContext(ctx context.Context, s Session) context.Context {
	return context.WithValue(ctx, ctxKey{}, s)
}

// FromContext returns the session [Manager.Middleware] or [NewContext]
// put in ctx, and whether there is one. A request without a valid
// session has none.
func FromContext(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(ctxKey{}).(Session)
	return s, ok
}
