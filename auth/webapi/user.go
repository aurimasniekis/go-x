package webapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/aurimasniekis/go-x/auth/oidc"
)

// Errors returned by UserStore implementations and by this package.
var (
	// ErrNotFound is what a [UserStore] lookup returns when no user matches.
	ErrNotFound = errors.New("webapi: not found")
	// ErrTOTPEnabled is what [UserStore.BeginTOTP] returns when the user
	// already has two-factor authentication on: a live secret is never
	// replaced by an enrollment.
	ErrTOTPEnabled = errors.New("webapi: two-factor authentication is already enabled")
	// ErrInvalidOption means [New] was given an unusable [Config] or option.
	ErrInvalidOption = errors.New("webapi: invalid option")
)

// User is an account as this package sees it. The service's own user type
// maps to it in its [UserStore].
//
// A User holds credentials: it prints as its ID and username only, in logs
// and with fmt.
type User struct {
	// ID is the stable account identifier. It is the session and token owner.
	ID string
	// Username is the sign-in name, unique, compared as stored. The API
	// trims and lower-cases what the client sends before looking it up, so
	// store usernames lower-case.
	Username string
	// DisplayName is shown in the UI. Empty falls back to Username.
	DisplayName string
	// PasswordHash is the PHC string made by auth/password, or empty for an
	// account that signs in through SSO only.
	PasswordHash string
	// TOTPSecret is the authenticator secret as stored: sealed when a
	// [Sealer] is configured (see [WithSealer]), raw otherwise. Empty when
	// the user never started enrollment. It is set while enrollment is
	// pending too; TOTPEnabled says whether it is live.
	TOTPSecret []byte
	// TOTPEnabled reports whether the second factor is on.
	TOTPEnabled bool
	// TOTPLastStep is the last TOTP time step redeemed: the replay guard.
	TOTPLastStep int64
}

// LogValue implements slog.LogValuer: only the ID and username are logged.
func (u User) LogValue() slog.Value {
	return slog.GroupValue(slog.String("id", u.ID), slog.String("username", u.Username))
}

// Format implements fmt.Formatter: only the ID and username are printed.
func (u User) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "webapi.User{ID:%q Username:%q}", u.ID, u.Username)
}

// RecoveryCode is one unused recovery code as the store keeps it.
type RecoveryCode struct {
	// ID identifies the code within the user's codes. Prefer IDs that are
	// never reused for another code of the same user; the API does not rely
	// on it, because [UserStore.UseRecoveryCode] also checks the digest.
	ID string
	// Digest is the keyed digest of the normalized code; never the code.
	Digest []byte
}

// UserStore is what the service implements over its database. A method
// called with a done context returns that context's error and changes
// nothing. Every method is safe for concurrent use, and every compare-and-swap method is one atomic
// statement: that is what makes a recovery code single-use and a TOTP step
// non-replayable, even across processes. The webapitest package checks an
// implementation against this contract.
type UserStore interface {
	// UserByUsername returns the user with this username (already trimmed
	// and lower-cased), or an error wrapping [ErrNotFound].
	UserByUsername(ctx context.Context, username string) (User, error)
	// UserByID returns the user, or an error wrapping [ErrNotFound].
	UserByID(ctx context.Context, id string) (User, error)
	// UserByIdentity returns the user linked to the OIDC identity
	// (issuer, subject), or an error wrapping [ErrNotFound]. Identities are
	// never matched by e-mail address.
	UserByIdentity(ctx context.Context, issuer, subject string) (User, error)
	// CreateFederated creates the user for a first SSO sign-in and links the
	// identity (c.Issuer, c.Subject) to it, in one transaction. It is called
	// only when the JIT rules (see [WithJIT]) allow the claims. The service
	// chooses the username and the grants; the API reloads the RBAC engine
	// afterwards. When the identity is already linked (two first sign-ins
	// raced), it creates nothing and returns the linked user with a nil
	// error, so one identity never gets two users.
	CreateFederated(ctx context.Context, c oidc.Claims) (User, error)
	// ReplacePasswordHash sets the hash to newHash only if it is still
	// oldHash (oldHash may be empty for an SSO-only account) and reports
	// whether it did.
	ReplacePasswordHash(ctx context.Context, userID, oldHash, newHash string) (bool, error)
	// BeginTOTP stores a pending secret (replacing an earlier pending one)
	// without enabling it. It returns [ErrTOTPEnabled] when two-factor is on.
	BeginTOTP(ctx context.Context, userID string, secret []byte) error
	// EnableTOTP turns two-factor on and replaces all recovery codes with
	// the given digests, setting the last step to step, but only if
	// two-factor is off and the stored secret equals secret. It reports
	// whether it did.
	EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) (bool, error)
	// DisableTOTP turns two-factor off and deletes the secret, the last
	// step and every recovery code.
	DisableTOTP(ctx context.Context, userID string) error
	// AdvanceTOTPStep sets the last step to next only if it is still prev
	// and reports whether it did. Exactly one of several racing redemptions
	// of the same code gets true.
	AdvanceTOTPStep(ctx context.Context, userID string, prev, next int64) (bool, error)
	// UnusedRecoveryCodes returns the recovery codes not yet used.
	UnusedRecoveryCodes(ctx context.Context, userID string) ([]RecoveryCode, error)
	// UseRecoveryCode marks the code used only if the user still has an
	// unused code with this ID AND this digest, and reports whether it did.
	// Checking the digest is what keeps a code that was replaced by
	// [UserStore.ReplaceRecoveryCodes] between the lookup and this call
	// from being redeemed, even when the store names codes by position.
	// Exactly one of several racing uses gets true. A code of another user
	// never matches.
	UseRecoveryCode(ctx context.Context, userID, codeID string, digest []byte) (bool, error)
	// ReplaceRecoveryCodes deletes every recovery code of the user, used or
	// not, and stores the digests as unused codes, atomically.
	ReplaceRecoveryCodes(ctx context.Context, userID string, digests [][]byte) error
}

// Sealer encrypts secrets at rest. keyring.Keyring.Sealer satisfies it, so
// this package does not import keyring. Seal and Open bind aad to the
// ciphertext: Open fails for any other aad. Implementations must be safe for
// concurrent use.
type Sealer interface {
	Seal(aad, plaintext []byte) ([]byte, error)
	Open(aad, sealed []byte) ([]byte, error)
}
