package webapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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
	// ErrIdentityLinked is what [IdentityLinker.LinkIdentity] returns when the
	// identity already belongs to another user. Nothing changes.
	ErrIdentityLinked = errors.New("webapi: identity is linked to another user")
	// ErrLastSignInMethod is what [IdentityLinker.UnlinkIdentity] returns when
	// removing the identity would leave the user with no password and no
	// identity. Nothing changes.
	ErrLastSignInMethod = errors.New("webapi: the last way to sign in cannot be removed")
	// ErrNotAllowed is what [UserStore.CreateFederated] may return (wrapped
	// or not) to refuse an account for an identity the JIT rules allowed:
	// the browser is sent back with sso_error=not_allowed instead of getting
	// a server error.
	ErrNotAllowed = errors.New("webapi: not allowed")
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
//
// The context of a write that a signed-in user asks for carries a
// [ChangeCheck] ([ChangeCheckFrom]). Calling it is optional: a store that
// does so calls it inside the transaction of the write, before it compares or
// writes anything, and returns its error. A compare-and-swap is then such a
// transaction rather than one statement. webapitest.RunChangeCheck checks it.
//
// With [WithStrictAudit] the context of an audited write also carries a
// [ChangeRecord] ([ChangeRecordFrom]). Calling it is optional too: a store that
// does so calls it last in the transaction of the write, when the write has
// changed something, and rolls back on its error. webapitest.RunChangeRecord
// checks it.
//
// After it stores a session or an API token, the API reads the account again
// and takes the session or token back when the account changed meanwhile.
// For that the lookups must show a committed change at once (no cache that
// outlives it, no lagging replica) and agree with each other on PasswordHash
// and TOTPEnabled; UserByID must also return TOTPSecret. A service that
// resets a password or two-factor, disables or deletes a user commits the
// account change first, ends the user's sessions
// (session.Manager.RevokeUser) second and revokes their API tokens third.
// One transaction for the change and the ending is enough only when the
// sessions are in the same database and its writers are serialized (SQLite
// BEGIN IMMEDIATE); otherwise end the sessions again after the commit, and
// revoke the tokens after that.
type UserStore interface {
	// UserByUsername returns the user with this username (already trimmed
	// and lower-cased), or an error wrapping [ErrNotFound].
	UserByUsername(ctx context.Context, username string) (User, error)
	// UserByID returns the user, or an error wrapping [ErrNotFound]. A user
	// the service has disabled must give [ErrNotFound] too: this lookup is
	// how sessions, API tokens and open streams ([API.EndWithSession]) learn
	// of it.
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
	// error, so one identity never gets two users; it should then also call
	// [ReportExisting], so that the API records one user.signup for the
	// account. It returns [ErrNotAllowed] to refuse the account.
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

// Identity is one SSO identity linked to a user.
type Identity struct {
	// Issuer and Subject are the OIDC identity, the pair UserByIdentity
	// looks up. Never an e-mail address.
	Issuer, Subject string
	// ProviderID is the configured provider's ID when the store knows it.
	// It may be empty: the API then finds the provider by issuer.
	ProviderID string
	// LinkedAt is when the identity was linked to the user.
	LinkedAt time.Time
}

// IdentityLinker is the optional extension of [UserStore] that lets a
// signed-in user link and unlink SSO identities. The API mounts POST
// /sso/{provider}/link, GET /identities and DELETE /identities/{id} only when
// the configured store implements it (and SSO is enabled). The identities
// stay in the service's own tables: a store that creates federated users
// already has them. webapitest.RunIdentities checks an implementation.
//
// The context of LinkIdentity and UnlinkIdentity may carry a [ChangeCheck]
// and a [ChangeRecord], as described for [UserStore].
type IdentityLinker interface {
	// LinkIdentity links (issuer, subject) to the user. It is idempotent for
	// the same user (nil error, nothing changes) and returns
	// [ErrIdentityLinked], changing nothing, when another user holds the
	// identity. It returns an error wrapping [ErrNotFound] for an unknown
	// user. Two racing links of one identity to two users: exactly one wins.
	LinkIdentity(ctx context.Context, userID, issuer, subject string) error
	// UnlinkIdentity removes the link of (issuer, subject) from the user. It
	// is idempotent: an identity the user does not hold (including one that
	// belongs to another user, which stays untouched) is not an error. It
	// returns [ErrLastSignInMethod], changing nothing, when the user holds the
	// identity, has no password (empty PasswordHash) and it is their only
	// identity. The check and the removal are one atomic step: of two
	// concurrent unlinks of a passwordless user's last two identities,
	// exactly one succeeds.
	//
	// An SQL store meets the atomic contract by locking the user row first
	// (SELECT … FOR UPDATE on it in the same transaction, then count the
	// identities and delete) or by running the transaction as SERIALIZABLE
	// and retrying on a serialization failure. One conditional DELETE (for
	// example DELETE … WHERE EXISTS another identity) under READ COMMITTED is
	// not enough: two concurrent statements each see the other's row and both
	// delete, which was shown on PostgreSQL.
	//
	// The API ends the user's other sessions that signed in through the
	// identity's issuer after a successful unlink, and those of an earlier
	// version whose provider is not configured any more; the store does
	// nothing about sessions.
	UnlinkIdentity(ctx context.Context, userID, issuer, subject string) error
	// Identities lists the user's identities, oldest link first. A user
	// without any gets an empty list and a nil error.
	Identities(ctx context.Context, userID string) ([]Identity, error)
}

// Sealer encrypts secrets at rest. keyring.Keyring.Sealer satisfies it, so
// this package does not import keyring. Seal and Open bind aad to the
// ciphertext: Open fails for any other aad. Implementations must be safe for
// concurrent use.
type Sealer interface {
	Seal(aad, plaintext []byte) ([]byte, error)
	Open(aad, sealed []byte) ([]byte, error)
}
