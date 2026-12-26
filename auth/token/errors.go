package token

import "errors"

// Errors returned by this package. Compare with [errors.Is]: most are
// wrapped with details, except [ErrInvalid], which is always returned
// as is.
var (
	// ErrInvalid is the only error [Manager.Authenticate] and
	// [Manager.ValidateID] return for a token that must be refused: malformed, unknown, revoked, expired,
	// used from an address outside its CIDRs, or refused by the owner
	// check. It is returned unwrapped and is the same value for every
	// cause, so the caller cannot leak which check failed. The cause goes
	// to the audit hook (see [WithAudit]).
	ErrInvalid = errors.New("token: invalid token")
	// ErrMalformed means a raw token does not have the shape of its
	// [Format]: wrong prefix, wrong length or characters outside the
	// base64url alphabet. Returned by [Format.Check].
	ErrMalformed = errors.New("token: malformed token")
	// ErrInvalidFormat means a [Format] was built from an invalid app or
	// kind, or is the zero Format.
	ErrInvalidFormat = errors.New("token: invalid format")
	// ErrInvalidKey means an [HMACKey] is too short, has version 0 or
	// repeats a version.
	ErrInvalidKey = errors.New("token: invalid key")
	// ErrInvalidCIDR means a source restriction cannot be parsed, is not
	// in canonical form, or is broader than allowed. Returned by
	// [ParseCIDRs] and [Manager.Issue].
	ErrInvalidCIDR = errors.New("token: invalid CIDR")
	// ErrInvalidTTL means a requested lifetime or expiry is negative or in
	// the past, outside the manager's bounds, "never expires" when that is
	// not allowed, a combination of [IssueInput.TTL],
	// [IssueInput.NeverExpires] and [IssueInput.ExpiresAt], or would
	// outlive an active child. Returned by [Manager.Issue] and
	// [Manager.SetExpiry].
	ErrInvalidTTL = errors.New("token: invalid lifetime")
	// ErrInvalidName means a token name is too long or not valid UTF-8.
	// Returned by [Manager.Issue] and [Manager.Rename].
	ErrInvalidName = errors.New("token: invalid name")
	// ErrInvalidParent means a child token cannot be issued under its
	// parent: the parent is unknown, revoked or expired, belongs to
	// another owner, the child would outlive it, be usable from
	// addresses the parent is not, or have a scope the manager cannot show
	// to be within the parent's (see [WithScopeCheck]). Returned by
	// [Manager.Issue], and by [Manager.SetExpiry] for an expiry past the
	// parent's.
	ErrInvalidParent = errors.New("token: invalid parent")
	// ErrNotFound means no record has the requested ID or digest. Stores
	// return it from [Store.Get], [Store.ByDigest], [Store.Touch] and
	// [Store.Revoke]; [Manager.Get], [Manager.Revoke] and
	// [Manager.RevokeReport] pass it on.
	ErrNotFound = errors.New("token: not found")
	// ErrDuplicate means [Store.Insert] was given a record whose ID or
	// digest is already stored.
	ErrDuplicate = errors.New("token: duplicate record")
	// ErrInvalidPurpose means a token purpose is too long, not valid UTF-8,
	// or missing where it is required. Returned by [Manager.Issue],
	// [Manager.IssuePurpose] and [Manager.FindPurpose].
	ErrInvalidPurpose = errors.New("token: invalid purpose")
	// ErrInvalidOwner means an owner ID is empty where one is required.
	// Returned by [Manager.RevokeOwner] and [Manager.RevokeOwnerTx].
	ErrInvalidOwner = errors.New("token: invalid owner")
	// ErrTxUnsupported means a Tx method of the [Manager] was called but
	// its store does not implement [TxStore]. Nothing was written.
	ErrTxUnsupported = errors.New("token: store does not support transactions")
	// ErrUpdateUnsupported means [Manager.Rename] or [Manager.SetExpiry]
	// (or their Tx variants) was called but the store does not implement
	// [Updater] (or [TxUpdater] for the Tx variants). Nothing was written.
	ErrUpdateUnsupported = errors.New("token: store does not support updates")
	// ErrRevokeReportUnsupported means [Manager.RevokeReport] or
	// [Manager.RevokeReportTx] was called but the store does not implement
	// [RevokeReporter] (or [TxRevokeReporter]). Nothing was revoked.
	ErrRevokeReportUnsupported = errors.New("token: store does not support revoke reports")
	// ErrPublicIDUnsupported means the store does not implement
	// [PublicIDStore]. Returned by [NewManager] for a format from
	// [NewPublicIDFormat], and by [Manager.FindByPublicID].
	ErrPublicIDUnsupported = errors.New("token: store does not support public identifiers")
	// ErrInvalidOption means [NewManager] was given an inconsistent
	// option, such as TTL bounds with min > max or a scope check for a
	// different scope type.
	ErrInvalidOption = errors.New("token: invalid option")
)

// Details wrapped inside the exported errors.
var (
	errInvalidPrefix = errors.New("invalid prefix")
	errHostBits      = errors.New("host bits set")
	errTooBroad      = errors.New("broader than")
	errPart          = errors.New("invalid prefix part")
)
