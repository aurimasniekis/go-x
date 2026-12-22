package session

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ReauthInput says what the user just proved, for
// [Manager.Reauthenticate]. At least one field must be set.
type ReauthInput struct {
	// Reauthenticated records that the user just proved a primary
	// credential again, such as the password: AuthAt is set to now.
	Reauthenticated bool
	// MFA records that the user just passed a second factor again:
	// MFAAt is set to now.
	MFA bool
}

// ReauthStore is a [Store] that can record a reauthentication on an
// existing session. It is optional: without it [Manager.Reauthenticate]
// returns [ErrReauthUnsupported]. [MemoryStore] implements it.
type ReauthStore interface {
	Store
	// Reauthenticate moves AuthAt and MFAAt of the session stored under
	// digest forward, as one atomic conditional update (SQL: WHERE
	// revoked_at IS NULL). A zero time leaves that field unchanged, and
	// so does a time earlier than the stored one. Nothing else changes:
	// not the ID, the digest, the CSRF secret, Limited, LastSeenAt or
	// ExpiresAt. It returns an error wrapping [ErrRevoked] when the
	// session is revoked and one wrapping [ErrNotFound] when no session
	// has the digest.
	Reauthenticate(ctx context.Context, digest []byte, authAt, mfaAt time.Time) error
}

// ReauthTxStore is a [ReauthStore] that can also write inside the
// caller's SQL transaction, for [Manager.ReauthenticateTx]. It is
// optional. [MemoryStore] implements it and ignores q.
type ReauthTxStore interface {
	ReauthStore
	TxStore
	// ReauthenticateTx is [ReauthStore.Reauthenticate] in the caller's
	// transaction, under the rules of [TxStore].
	ReauthenticateTx(ctx context.Context, q Querier, digest []byte, authAt, mfaAt time.Time) error
}

// Reauthenticate records on the session of token that the user just
// confirmed the password, a second factor or both, and returns the
// updated session. It changes AuthAt and MFAAt in place: the token, the
// session ID and the CSRF secret stay, so the cookie and the CSRF token
// held by other tabs keep working. Use it to satisfy
// [Manager.RequireRecent] again.
//
// Use it only for a confirmation that leaves the session's privilege
// unchanged. For a change of privilege (a role change, an administrator
// mode, linking an identity) use [Manager.Rotate].
//
// The absolute lifetime is not extended: a token that was never replaced
// must not live longer. Rotate with [RotateInput.Reauthenticated] to
// start it again.
//
// A limited session ([Session.Limited]) stays limited. Finishing its
// second factor is a change of privilege and must rotate: with
// in.MFA set, Reauthenticate returns [ErrRotateRequired] and changes
// nothing.
//
// It returns [ErrUnauthorized] like [Manager.Validate], an error
// wrapping [ErrInvalidInput] when neither field of in is set,
// [ErrReauthUnsupported] when the store does not implement
// [ReauthStore], and store errors wrapped. To write in a SQL
// transaction of your own, use [Manager.ReauthenticateTx].
func (m *Manager) Reauthenticate(ctx context.Context, token string, in ReauthInput) (Session, error) {
	rs, ok := m.st.(ReauthStore)
	if !ok {
		return Session{}, ErrReauthUnsupported
	}
	return m.reauthenticate(ctx, token, in, m.direct(), rs.Reauthenticate)
}

// ReauthenticateTx is [Manager.Reauthenticate] in the caller's
// transaction, so that it commits or rolls back with whatever proved the
// user, such as a used recovery code. The audit event waits for the
// commit (see [TxQuerier]). Use the returned session only after the
// commit.
//
// It returns [ErrTxUnsupported] when the store does not implement
// [TxStore], [ErrReauthUnsupported] when it does not implement
// [ReauthTxStore], and the errors of [Manager.Reauthenticate].
func (m *Manager) ReauthenticateTx(ctx context.Context, q TxQuerier, token string, in ReauthInput) (Session, error) {
	o, err := m.inTxCommit(q)
	if err != nil {
		return Session{}, err
	}
	rs, ok := m.st.(ReauthTxStore)
	if !ok {
		return Session{}, ErrReauthUnsupported
	}
	return m.reauthenticate(ctx, token, in, o, func(ctx context.Context, d []byte, authAt, mfaAt time.Time) error {
		return rs.ReauthenticateTx(ctx, q, d, authAt, mfaAt)
	})
}

// reauthenticate is [Manager.Reauthenticate] over o and update.
func (m *Manager) reauthenticate(ctx context.Context, token string, in ReauthInput, o ops, update func(context.Context, []byte, time.Time, time.Time) error) (Session, error) {
	if !in.Reauthenticated && !in.MFA {
		return Session{}, fmt.Errorf("%w: nothing to record", ErrInvalidInput)
	}
	s, digest, err := m.check(ctx, token, o.byDigest)
	if err != nil {
		return Session{}, err
	}
	if in.MFA && s.Limited {
		return Session{}, ErrRotateRequired
	}
	now := m.clock()
	var authAt, mfaAt time.Time
	if in.Reauthenticated {
		authAt = now
	}
	if in.MFA {
		mfaAt = now
	}
	if err := update(ctx, digest, authAt, mfaAt); err != nil {
		if errors.Is(err, ErrRevoked) || errors.Is(err, ErrNotFound) {
			// A concurrent call revoked or rotated the token first.
			m.reject(ctx, ReasonRevoked, &s)
			return Session{}, ErrUnauthorized
		}
		return Session{}, fmt.Errorf("session: reauthenticate: %w", err)
	}
	if authAt.After(s.AuthAt) {
		s.AuthAt = authAt
	}
	if mfaAt.After(s.MFAAt) {
		s.MFAAt = mfaAt
	}
	id, userID := s.ID, s.UserID
	o.after(func() {
		m.emit(context.WithoutCancel(ctx), Event{Type: EventReauthenticated, At: now, SessionID: id, UserID: userID})
	})
	return s, nil
}
