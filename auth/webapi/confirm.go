package webapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/auth/password"
)

// reasonAccountChanged is the revoke and audit reason of a session or token
// that is taken back because the account changed while it was being made.
const reasonAccountChanged = "account_changed"

// reasonSessionEnded is the audit reason of a change of a session that ended
// while the change was being made.
const reasonSessionEnded = "session_ended"

// reasonAuditFailed is the revoke reason of a session taken back because its
// event could not be stored (see [WithStrictAudit]).
const reasonAuditFailed = "audit_failed"

// relied is what a request relied on when it was allowed a session or a
// token. [API.confirm] checks it again once that exists.
type relied struct {
	// user is the account as read, or verified, when the request was allowed.
	user User
	// password is what this request verified, empty when it checked none. A
	// hash that changed is checked against it, so that a rehash by a
	// concurrent sign-in is not taken for a password change.
	password string
	// anyPassword and anyTOTP say that the password, or the second factor,
	// played no part: an SSO sign-in.
	anyPassword, anyTOTP bool
	// allowTOTPOn says that two-factor turned on since is no refusal: the
	// request enrolls it, and its write compares that itself.
	allowTOTPOn bool
	// newSession is set for a sign-in, as opposed to a change of a session.
	newSession bool
	// issuer and subject are the SSO identity the request proved, if any.
	issuer, subject string
}

// confirm reads the account again. It must run after the session or token
// was stored: a service commits the change of the account before it ends the
// sessions, so either this read sees the change or the ending sees the session.
// It returns the account as it is now, [ErrAccountChanged] when the request
// would not be allowed any more, and any other error when that cannot be told.
func (a *API) confirm(ctx context.Context, was relied) (User, error) {
	now, err := a.cfg.Users.UserByID(ctx, was.user.ID)
	if errors.Is(err, ErrNotFound) {
		return User{}, ErrAccountChanged
	}
	if err != nil {
		return User{}, fmt.Errorf("load user: %w", err)
	}
	if err := a.unchanged(ctx, was, now); err != nil {
		return User{}, err
	}
	if was.issuer != "" {
		linked, err := a.cfg.Users.UserByIdentity(ctx, was.issuer, was.subject)
		if errors.Is(err, ErrNotFound) || (err == nil && linked.ID != now.ID) {
			return User{}, ErrAccountChanged
		}
		if err != nil {
			return User{}, fmt.Errorf("load identity: %w", err)
		}
	}
	return now, nil
}

// unchanged returns nil when the password and the second factor of now still
// allow what was relied on, [ErrAccountChanged] when not, and any other error
// when that cannot be told.
func (a *API) unchanged(ctx context.Context, was relied, now User) error {
	if !was.anyTOTP {
		switch {
		// Reset.
		case was.user.TOTPEnabled && !now.TOTPEnabled:
			return ErrAccountChanged
		// Enrolled again with another secret. A new session is not compared:
		// it is limited until the current second factor, and the lookup of a
		// sign-in need not return the secret.
		case was.user.TOTPEnabled && !was.newSession && !bytes.Equal(now.TOTPSecret, was.user.TOTPSecret):
			return ErrAccountChanged
		// Turned on: the request was allowed without it.
		case !was.allowTOTPOn && !was.user.TOTPEnabled && now.TOTPEnabled:
			return ErrAccountChanged
		}
	}
	if !was.anyPassword && now.PasswordHash != was.user.PasswordHash {
		return a.samePassword(ctx, now.PasswordHash, was.password)
	}
	return nil
}

// samePassword returns nil when pw, verified against an earlier hash of the
// account, is also the password of hash.
func (a *API) samePassword(ctx context.Context, hash, pw string) error {
	if hash == "" || pw == "" {
		return ErrAccountChanged
	}
	ok, _, err := a.hasher.Verify(ctx, hash, pw)
	switch {
	// A hash written to lock the account is a change, not a failure.
	case errors.Is(err, password.ErrMalformedHash), errors.Is(err, password.ErrUnsupportedHash):
		return ErrAccountChanged
	case err != nil:
		return fmt.Errorf("verify password: %w", err)
	case !ok:
		return ErrAccountChanged
	}
	return nil
}

// discardSession revokes a session that was never handed to the client. A
// failure is only logged: nobody has the token.
func (a *API) discardSession(ctx context.Context, tok, reason string) {
	ctx, cancel := detached(ctx)
	defer cancel()
	if err := a.cfg.Sessions.Revoke(ctx, tok, reason); err != nil {
		a.set.log.WarnContext(ctx, "webapi: revoke refused session", "err", err)
	}
}
