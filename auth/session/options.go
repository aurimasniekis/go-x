package session

import (
	"context"
	"io"
	"time"
)

// Default settings of a [Manager].
const (
	// DefaultIdle is how long a session may go unused before it is
	// refused.
	DefaultIdle = 30 * time.Minute
	// DefaultAbsolute is the longest a session lives, however active.
	DefaultAbsolute = 12 * time.Hour
	// DefaultReauthWindow is how recent a primary authentication (or a
	// second factor) must be for [Manager.RequireRecent].
	DefaultReauthWindow = 5 * time.Minute
	// DefaultTouchEvery is how often the last use of a session is
	// written.
	DefaultTouchEvery = time.Minute
)

// Option configures a [Manager]. Options are applied in order.
type Option func(*config)

// config holds the settings options change.
type config struct {
	idle       time.Duration
	absolute   time.Duration
	reauth     time.Duration
	touchEvery time.Duration
	namespace  string
	hasher     Hasher
	now        func() time.Time
	rand       io.Reader
	ids        func() string
	audit      func(context.Context, Event)
	revs       *Revocations
	verify     func(context.Context, Session) error
	retention  time.Duration
}

// WithIdle sets how long a session may go unused before it is refused.
// Default: [DefaultIdle]. [NewManager] fails with [ErrInvalidOption]
// unless 0 < d <= the absolute lifetime and d is longer than the touch
// interval.
func WithIdle(d time.Duration) Option { return func(c *config) { c.idle = d } }

// WithAbsolute sets the longest a session lives from its creation (or
// its last reauthentication), however active it is. Default:
// [DefaultAbsolute].
func WithAbsolute(d time.Duration) Option { return func(c *config) { c.absolute = d } }

// WithReauthWindow sets how recent a primary authentication or second
// factor must be for [Manager.RequireRecent]. Default:
// [DefaultReauthWindow]. It must be positive.
func WithReauthWindow(d time.Duration) Option { return func(c *config) { c.reauth = d } }

// WithTouchEvery sets how often [Manager.Authenticate] writes a
// session's last use: only when at least d has passed since the stored
// one. This keeps a busy session from writing on every request; the
// cost is that the idle timeout may end up to d early. Default:
// [DefaultTouchEvery]. Zero writes on every request; negative values
// count as zero.
func WithTouchEvery(d time.Duration) Option {
	return func(c *config) { c.touchEvery = max(d, 0) }
}

// WithNamespace sets the name that separates this application's
// digests and CSRF tokens from other applications', such as "acme".
// The default hasher uses the domain namespace + "/session/v1" and CSRF
// tokens namespace + "/csrf/v1". Default: empty.
//
// Changing it makes every stored session unusable.
func WithNamespace(ns string) Option { return func(c *config) { c.namespace = ns } }

// WithHasher sets how tokens are digested for lookup. The default is
// [NewSHA256] with the domain namespace + "/session/v1". Use [NewHMAC]
// when a server-side key is available. A nil hasher keeps the default.
func WithHasher(h Hasher) Option {
	return func(c *config) {
		if h != nil {
			c.hasher = h
		}
	}
}

// WithClock sets the source of the current time, for tests. Default:
// [time.Now]. A nil function keeps the default.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithRand sets the source of session tokens and CSRF secrets, for
// tests. Default: [crypto/rand.Reader]. Anything else in production
// makes tokens guessable. A nil reader keeps the default.
func WithRand(r io.Reader) Option {
	return func(c *config) {
		if r != nil {
			c.rand = r
		}
	}
}

// WithIDFunc sets how session IDs ([Session.ID]) are made. Default: a
// "ses_" and a lowercase ULID, such as "ses_01hf7yat0004hmasw9nf6yy093",
// from a generator that reads the manager's clock, so IDs sort by creation time. IDs must be unique; they are not secret. A
// nil function keeps the default.
func WithIDFunc(ids func() string) Option {
	return func(c *config) {
		if ids != nil {
			c.ids = ids
		}
	}
}

// WithRevocations sets the [Revocations] the manager notifies after it
// revokes sessions ([Manager.Revoke], [Manager.RevokeID],
// [Manager.RevokeIDReport], [Manager.RevokeUser], [Manager.RevokeScope]
// and the rotation of [Manager.Rotate]), and the one [Manager.Watch] registers streams with.
// The transactional methods notify only after the caller's transaction
// commits. A signal means "check again", not "revoked". Default: none.
func WithRevocations(r *Revocations) Option { return func(c *config) { c.revs = r } }

// WithCheck sets an extra validity check that [Manager.Authenticate],
// [Manager.Validate], [Manager.ValidateTx], [Manager.ValidateID],
// [Manager.Rotate] and [Manager.Reauthenticate] (and so both middlewares)
// run after the built-in ones and before the use is recorded. Use it
// for rules the store cannot express, such as "the signing key
// generation kept in [Session.Data] is still the current one" or "the
// link in [Session.Scope] is still active". The function gets a copy of
// the session. Returning [ErrUnauthorized] (or an error wrapping it)
// refuses the session with [ReasonCheck]; any other error is returned
// wrapped, as "could not check". It runs on every request: keep it
// fast, and make it safe for concurrent use. A nil function keeps no
// check, the default.
func WithCheck(check func(ctx context.Context, s Session) error) Option {
	return func(c *config) { c.verify = check }
}

// WithAudit sets a hook called synchronously after a session is
// created, rotated, reauthenticated, revoked or refused, after a failed touch and after
// a purge. A refusal by [Manager.ValidateTx] is not reported. It never
// receives tokens, digests or CSRF secrets. Keep it fast; it runs on the
// request path. Default: none.
func WithAudit(hook func(ctx context.Context, e Event)) Option {
	return func(c *config) { c.audit = hook }
}

// EventType says what an [Event] reports.
type EventType int

// Event types.
const (
	// EventCreated: a session was created.
	EventCreated EventType = iota + 1
	// EventRejected: a token was refused; [Event.Reason] says why.
	EventRejected
	// EventRotated: a session was replaced by a new one;
	// [Event.PreviousID] is the old session.
	EventRotated
	// EventRevoked: one session was revoked; [Event.Detail] holds the
	// revoke reason.
	EventRevoked
	// EventRevokedUser: sessions of a user were revoked;
	// [Event.Count] says how many, [Event.SessionID] is the one kept.
	EventRevokedUser
	// EventTouchFailed: a session was accepted but writing its last use
	// failed; [Event.Err] holds the store error.
	EventTouchFailed
	// EventPurged: old sessions were deleted; [Event.Count] says how many.
	EventPurged
	// EventRevokedScope: the sessions of a scope were revoked;
	// [Event.Scope] is the scope and [Event.Count] says how many.
	EventRevokedScope
	// EventReauthenticated: a confirmation was recorded on a session
	// ([Manager.Reauthenticate]).
	EventReauthenticated
)

// String returns the event type in lowercase, such as "rejected".
func (t EventType) String() string {
	switch t {
	case EventCreated:
		return "created"
	case EventRejected:
		return "rejected"
	case EventRotated:
		return "rotated"
	case EventRevoked:
		return "revoked"
	case EventRevokedUser:
		return "revoked_user"
	case EventTouchFailed:
		return "touch_failed"
	case EventPurged:
		return "purged"
	case EventRevokedScope:
		return "revoked_scope"
	case EventReauthenticated:
		return "reauthenticated"
	default:
		return "unknown"
	}
}

// Reason is why a token was refused.
type Reason string

// Refusal reasons.
const (
	ReasonMalformed Reason = "malformed" // not the shape of a session token
	ReasonUnknown   Reason = "unknown"   // no session has its digest
	ReasonRevoked   Reason = "revoked"   // the session is revoked
	ReasonIdle      Reason = "idle"      // unused for longer than the idle timeout
	ReasonExpired   Reason = "expired"   // past its absolute lifetime
	ReasonCheck     Reason = "check"     // refused by the function of WithCheck
)

// Event is what the audit hook receives (see [WithAudit]). It holds no
// tokens, digests or CSRF secrets.
type Event struct {
	// Type says what happened.
	Type EventType
	// Reason is set for [EventRejected].
	Reason Reason
	// At is the manager's time of the event.
	At time.Time
	// SessionID and UserID identify the session, when known. They are
	// empty for malformed and unknown tokens.
	SessionID string
	UserID    string
	// PreviousID is the replaced session for [EventRotated].
	PreviousID string
	// Scope is the revoked scope for [EventRevokedScope].
	Scope string
	// Detail is the revoke reason for [EventRevoked],
	// [EventRevokedUser] and [EventRevokedScope].
	Detail string
	// Count is the number of sessions for [EventRevokedUser] and
	// [EventPurged] and [EventRevokedScope].
	Count int64
	// Err is a store's error that the event carries: the failed write for
	// [EventTouchFailed]; for [EventRejected] from a refused
	// [Manager.Rotate], that the new session could not be revoked and
	// stays stored; for [EventRevokedUser] and [EventRevokedScope], that
	// the second call to the store failed, so Count may be short and the
	// revocation should be run again. It is nil otherwise.
	Err error
}
