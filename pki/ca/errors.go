package ca

import "errors"

// Errors of this package. Methods wrap them with details; match with
// [errors.Is].
var (
	// ErrInvalidOption is returned by [New] for a bad argument or option.
	ErrInvalidOption = errors.New("ca: invalid option")
	// ErrInvalidDomain is returned for a domain name that is empty, longer
	// than 100 bytes, not UTF-8 or containing control characters.
	ErrInvalidDomain = errors.New("ca: invalid domain")
	// ErrInvalidRequest is returned for a bad Spec, LeafRequest or host.
	ErrInvalidRequest = errors.New("ca: invalid request")
	// ErrInvalidCA is returned for external certificates or keys that cannot
	// serve as a CA here.
	ErrInvalidCA = errors.New("ca: unusable CA certificate")
	// ErrUnknownDomain is returned for a domain that was never created. A
	// domain is never created by asking for a certificate.
	ErrUnknownDomain = errors.New("ca: unknown domain")
	// ErrUnknownGeneration is returned for a generation number the domain
	// does not have.
	ErrUnknownGeneration = errors.New("ca: unknown generation")
	// ErrExists is returned by Create for a domain that has a generation.
	ErrExists = errors.New("ca: domain already has a CA")
	// ErrConflict is returned when the stored document changed since the
	// Manager read it. Reload, look again and retry.
	ErrConflict = errors.New("ca: conflicting change")
	// ErrState is returned for a change the current states do not allow.
	ErrState = errors.New("ca: not allowed in this state")
	// ErrTooEarly is returned by Activate and Retire before their waiting
	// time has passed.
	ErrTooEarly = errors.New("ca: too early")
	// ErrNotConfirmed is returned when the activate or retire check refuses,
	// or when a retire check is needed and none is set.
	ErrNotConfirmed = errors.New("ca: not confirmed")
	// ErrNoActive is returned when the domain has no active generation, such
	// as after the active one was revoked.
	ErrNoActive = errors.New("ca: no active generation")
	// ErrExternal is returned for an operation that needs a root key the
	// Manager does not have.
	ErrExternal = errors.New("ca: root belongs to somebody else")
	// ErrNoRequest is returned by Install when no request is pending.
	ErrNoRequest = errors.New("ca: no pending certificate request")
	// ErrNoKey is returned when an external generation's key or Signer is
	// not available in this process; see WithExternalKeys.
	ErrNoKey = errors.New("ca: signing key not available")
	// ErrSeal is returned when a stored key cannot be sealed or opened: the
	// wrong Sealer, or a key moved from another domain or generation.
	ErrSeal = errors.New("ca: cannot seal or open a stored key")
	// ErrCorrupt is returned for a stored document that cannot be read.
	ErrCorrupt = errors.New("ca: corrupt document")
	// ErrExpired is returned when the issuer or its root is not valid now.
	ErrExpired = errors.New("ca: CA certificate not valid now")
	// ErrNotPermitted is returned when a certificate for the names would not
	// verify against the root, for example because of name constraints.
	ErrNotPermitted = errors.New("ca: certificate would not verify")
	// ErrSigner is returned when a [Signer] fails or returns a certificate
	// that is not what was asked for.
	ErrSigner = errors.New("ca: signer refused or returned a wrong certificate")
)
