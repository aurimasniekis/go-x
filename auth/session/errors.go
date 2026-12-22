package session

import "errors"

// Errors returned by this package. Compare with [errors.Is]. Most are
// wrapped with details; [ErrUnauthorized] is always returned as is.
var (
	// ErrUnauthorized is the only error [Manager.Authenticate],
	// [Manager.Validate] and [Manager.Rotate] return for a token that must
	// be refused (and [Manager.Reauthenticate] and [Manager.ValidateID] for
	// a session that must be): malformed, unknown, revoked, idle too long or past its
	// absolute lifetime. It is returned unwrapped and is the same value for
	// every cause, so a caller cannot leak which check failed. The cause
	// goes to the audit hook (see [WithAudit]).
	ErrUnauthorized = errors.New("session: unauthorized")
	// ErrReauthRequired means the session's last primary authentication
	// is older than the reauthentication window, or the session is
	// limited. Returned by [Manager.RequireRecent].
	ErrReauthRequired = errors.New("session: recent authentication required")
	// ErrMFARequired means an action needs a second factor passed within
	// the reauthentication window and the session has none, or the
	// session is limited. Returned by [Manager.RequireRecent].
	ErrMFARequired = errors.New("session: recent second factor required")
	// ErrCrossOrigin means an unsafe request did not prove it came from
	// the application's own origin. The middleware passes it to
	// [MiddlewareConfig.OnError].
	ErrCrossOrigin = errors.New("session: cross-origin request")
	// ErrCSRF means an unsafe request with a session lacked a valid CSRF
	// token. The middleware passes it to [MiddlewareConfig.OnError].
	ErrCSRF = errors.New("session: invalid CSRF token")
	// ErrNotFound means no session has the requested digest or ID. Stores
	// return it from [Store.ByDigest], [Store.Touch], [Store.Revoke] and
	// [Store.RevokeID]; [Manager.RevokeID] passes it on.
	ErrNotFound = errors.New("session: not found")
	// ErrRevoked means [Store.Revoke] found the session already revoked,
	// so this call did not revoke it. Exactly one of several concurrent
	// revocations of a session gets nil; the others get an error
	// wrapping ErrRevoked. [Manager.Rotate] relies on it to have one
	// winner.
	ErrRevoked = errors.New("session: already revoked")
	// ErrDuplicate means [Store.Create] was given a session whose ID or
	// digest is already stored.
	ErrDuplicate = errors.New("session: duplicate session")
	// ErrInvalidInput means a method was given input it cannot act on,
	// such as [Manager.Create] with an empty user ID or
	// [Manager.Reauthenticate] with nothing to record.
	ErrInvalidInput = errors.New("session: invalid input")
	// ErrInvalidKey means an [HMACKey] is too short, has version 0 or
	// repeats a version.
	ErrInvalidKey = errors.New("session: invalid key")
	// ErrScopeUnsupported means [Manager.RevokeScope] was called, or a
	// session was created or rotated with a non-empty [Session.Scope],
	// but the configured [Store] does not implement [ScopeStore]: it
	// would drop the scope, and rules keyed on it would see none.
	ErrScopeUnsupported = errors.New("session: store does not support scopes")
	// ErrInvalidOption means [NewManager] was given a nil store,
	// inconsistent lifetimes, such as an idle timeout longer than the
	// absolute lifetime, or a retention its store cannot honor.
	ErrInvalidOption = errors.New("session: invalid option")
	// ErrRotateRequired means [Manager.Reauthenticate] was asked to
	// record the second factor of a limited session, which is a change of
	// privilege: call [Manager.Rotate] with [RotateInput.MFA] instead.
	ErrRotateRequired = errors.New("session: rotation required")
	// ErrReauthUnsupported means [Manager.Reauthenticate] was called but
	// the configured [Store] does not implement [ReauthStore] (or, for
	// [Manager.ReauthenticateTx], [ReauthTxStore]).
	ErrReauthUnsupported = errors.New("session: store does not support reauthentication")
	// ErrIDUnsupported means [Manager.ValidateID] was called but the
	// configured [Store] does not implement [IDStore].
	ErrIDUnsupported = errors.New("session: store does not support lookup by ID")
	// ErrReportUnsupported means [Manager.RevokeIDReport] was called but
	// the configured [Store] does not implement [ReportStore] (or, for
	// [Manager.RevokeIDReportTx], [ReportTxStore]).
	ErrReportUnsupported = errors.New("session: store does not report revocations")
)
