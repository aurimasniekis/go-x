package oauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// Token endpoint authentication methods of a confidential client.
const (
	authNone        = "none"
	authSecretBasic = "client_secret_basic"
	authSecretPost  = "client_secret_post"
)

// RotateClientSecret issues a new secret for a confidential client that was
// registered at run time and returns it; this is the only time it exists in
// clear text. With a positive grace the previous secret stays valid for that
// long, so that the client can be reconfigured without an outage. With a zero
// grace, the choice after a leak, it stops working at once. At most two
// secrets are valid: rotating again drops the older one. Grants and tokens
// are not touched; revoke them with [Server.RevokeGrant].
//
// The method does not check who is asking: authorize the caller first.
//
// It returns an error wrapping [ErrNotFound] when there is no confidential
// client with this ID (public, static and metadata-document clients have no
// secret to rotate), one wrapping [ErrInvalidOption] for a negative grace or
// a store that does not implement [ClientSecretStore], and store errors
// wrapped. It does not need [WithConfidentialClients], which only controls
// registration.
func (s *Server[S]) RotateClientSecret(ctx context.Context, clientID string, grace time.Duration) (string, error) {
	fail := func(err error) (string, error) { return "", fmt.Errorf("oauth: rotate client secret: %w", err) }
	st, ok := s.st.(ClientSecretStore)
	if !ok {
		return fail(fmt.Errorf("%w: the store does not implement ClientSecretStore", ErrInvalidOption))
	}
	if grace < 0 {
		return fail(fmt.Errorf("%w: negative grace period", ErrInvalidOption))
	}
	if s.fmtConfidential.Check(clientID) != nil {
		return fail(notFound("confidential client"))
	}
	secret, digest, err := s.newSecret(s.fmtSecret)
	if err != nil {
		return fail(err)
	}
	var oldExpiresAt time.Time
	if grace > 0 {
		oldExpiresAt = s.now().Add(grace)
	}
	if err := st.RotateClientSecret(ctx, clientID, digest, oldExpiresAt); err != nil {
		return fail(err)
	}
	s.emit(ctx, Event{Type: EventClientSecretRotated, ClientID: clientID})
	return secret, nil
}

// checkRegisteredSecret reports whether secret authenticates the
// confidential client id, registered at run time.
func (s *Server[S]) checkRegisteredSecret(ctx context.Context, id, secret string) (bool, error) {
	c, err := s.st.Client(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get client: %w", err)
	}
	grace := s.now().Before(c.OldSecretExpiresAt)
	match := 0
	// The secret may be stored under an older hashing key; compare every
	// candidate, so that timing does not say which one matched.
	for _, d := range s.lookupDigests(s.fmtSecret, secret) {
		match |= subtle.ConstantTimeCompare(d, c.SecretDigest)
		if grace {
			match |= subtle.ConstantTimeCompare(d, c.OldSecretDigest)
		}
	}
	return match == 1, nil
}

// throttle runs a client secret check under the persistent backoff of the
// client and the address.
func (s *Server[S]) throttle(ctx context.Context, ip, id string, check func() (bool, error)) *Error {
	att, err := s.cfg.limits.ClientAuth.Attempt(ctx, clientKey(id), "oauth-ip:"+ratelimit.IPKey(ip))
	if err != nil && !att.Allowed {
		if att.RetryAfter > 0 {
			return rateLimited(att.RetryAfter)
		}
		return internalError("client auth throttle", err)
	}
	if !att.Allowed {
		return rateLimited(att.RetryAfter)
	}
	// The outcome must be recorded even if the client hangs up.
	done := context.WithoutCancel(ctx)
	ok, err := check()
	if err != nil {
		_ = att.Succeed(done) // nothing was proven either way: do not count it
		return internalError("check client secret", err)
	}
	if !ok {
		_ = att.Fail(done)
		return invalidClient()
	}
	_ = att.Succeed(done, clientKey(id))
	return nil
}
