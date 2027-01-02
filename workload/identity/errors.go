package identity

import "errors"

// Errors returned by this package. Compare with [errors.Is].
var (
	// ErrInvalid means an enrollment token, lease token or lease ID is
	// refused: malformed, unknown, used, revoked, expired, of the other kind,
	// created more than a minute in the future of the server's clock or used
	// from an address outside its CIDRs. It is returned unwrapped and
	// is the same value for every cause, so a caller cannot leak which check
	// failed. Returned by [Manager.Enroll], [Manager.Authenticate],
	// [Manager.Renew] and [Manager.Validate].
	ErrInvalid = errors.New("identity: invalid credential")
	// ErrInvalidClaims means [Claims], or a tenant or workload ID given to
	// look something up, break the limits documented on [Claims].
	ErrInvalidClaims = errors.New("identity: invalid claims")
	// ErrInvalidName means a string is not one that [Name.String] writes.
	// Returned by [ParseName].
	ErrInvalidName = errors.New("identity: invalid identity string")
	// ErrInvalidTTL means [EnrollmentInput.TTL] is shorter than [MinTTL] or
	// longer than the manager's enrollment lifetime.
	ErrInvalidTTL = errors.New("identity: invalid lifetime")
	// ErrInvalidOption means [New] was given a store or an option it cannot
	// use.
	ErrInvalidOption = errors.New("identity: invalid option")
	// ErrNotFound means [Manager.RevokeLease] knows no lease with that ID in
	// that tenant.
	ErrNotFound = errors.New("identity: not found")
	// ErrAudit means an operation whose audit record is required was refused
	// because the record could not be written (see [WithBestEffortAudit]). No
	// token was handed out and no lease was extended.
	ErrAudit = errors.New("identity: audit record not written")
)
