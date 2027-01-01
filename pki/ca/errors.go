package ca

import (
	"errors"
	"fmt"
)

// StillTrustedError says that a revocation is saved, and that clients with
// the current bundle still accept certificates made with revoked keys, through
// the root of generation Through. It matches [ErrStillTrusted].
type StillTrustedError struct {
	Domain     string
	Generation int64 // the revoked generation
	Through    int64 // the generation whose root still accepts its keys
	// SharedRoot reports that the trust runs through a CA above the issuer
	// that somebody else signed: a shared root or intermediate, or a cross
	// certificate of theirs in another chain. The Manager cannot end it alone:
	// move to certificates without it and remove Through, or have the owner
	// make new ones. Otherwise Through's root signed a cross certificate for
	// the revoked generation: rotate while it is active, then retire or revoke
	// it.
	SharedRoot bool
	// ThroughAll lists every generation whose root accepts one of the keys,
	// Through included.
	ThroughAll []int64
	// Also lists the older generations that [Manager.Revoke] revoked together
	// with Generation.
	Also []int64
}

// Error implements error.
func (e *StillTrustedError) Error() string {
	how := "whose root cross-signed it: rotate that root"
	if e.SharedRoot {
		how = "through a certificate above the issuer that somebody else signed: new certificates from them are needed"
	}
	also := ""
	if len(e.Also) > 0 {
		also = fmt.Sprintf(" (generations revoked with it: %v)", e.Also)
	}
	return fmt.Sprintf("ca: generation %d of %q is revoked and saved%s, but keys are still trusted through generation %d, %s",
		e.Generation, e.Domain, also, e.Through, how)
}

// Unwrap makes errors.Is match [ErrStillTrusted].
func (e *StillTrustedError) Unwrap() error { return ErrStillTrusted }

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
	// ErrStillTrusted is matched by the [StillTrustedError] that
	// [Manager.Revoke] returns after it saved the revocation.
	ErrStillTrusted = errors.New("ca: revoked, but still trusted")
	// ErrRevoked is returned by Adopt and Install for a certificate or key
	// that a revoked generation of the domain had, and for a chain that would
	// make such a key trusted again.
	ErrRevoked = errors.New("ca: certificate or key was revoked")
	// ErrWiderConstraints is returned by Announce for a Spec that permits
	// what the active generation does not, without Spec.AllowWider or
	// Spec.Unconstrained.
	ErrWiderConstraints = errors.New("ca: spec permits more than the active generation")
	// ErrStale is returned when the loaded domain is older than the maximum
	// age and cannot be read again; see WithMaxStateAge.
	ErrStale = errors.New("ca: domain not read from the store for too long")
	// ErrExpiring is reported by Maintain for a CA certificate that it cannot
	// renew and that ends soon.
	ErrExpiring = errors.New("ca: CA certificate ends soon")
)
