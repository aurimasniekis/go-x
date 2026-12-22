package oauth

import (
	"context"
	"crypto/subtle"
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

// RotateClientSecret issues a new secret for a stored confidential client,
// self-registered or managed, and returns it; this is the only time it exists in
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
// registration. With [WithTransactor] it runs in one transaction.
func (s *Server[S]) RotateClientSecret(ctx context.Context, clientID string, grace time.Duration) (string, error) {
	if _, ok := s.st.(ClientSecretStore); !ok {
		return "", rotateError(fmt.Errorf("%w: the store does not implement ClientSecretStore", ErrInvalidOption))
	}
	if err := s.checkRotation(clientID, grace); err != nil {
		return "", rotateError(err)
	}
	var secret string
	err := s.atomically(ctx, "oauth.rotate_client_secret", func(c change[S]) (err error) {
		secret, err = c.rotateClientSecret(ctx, clientID, grace)
		return err
	})
	if err != nil {
		return "", rotateError(err)
	}
	return secret, nil
}

// RotateClientSecretTx is [Server.RotateClientSecret] in the caller's
// transaction. It returns [ErrTxUnsupported] when the store does not
// implement [TxStore], and the errors of RotateClientSecret; on an error roll
// the transaction back. Give the secret to the client only after the commit:
// after a rollback it does not work.
func (s *Server[S]) RotateClientSecretTx(ctx context.Context, q TxQuerier, clientID string, grace time.Duration) (string, error) {
	c, err := s.within(q)
	if err != nil {
		return "", err
	}
	if err := s.checkRotation(clientID, grace); err != nil {
		return "", rotateError(err)
	}
	secret, err := c.rotateClientSecret(ctx, clientID, grace)
	if err != nil {
		return "", rotateError(err)
	}
	return secret, nil
}

func rotateError(err error) error { return fmt.Errorf("oauth: rotate client secret: %w", err) }

func (s *Server[S]) checkRotation(clientID string, grace time.Duration) error {
	if grace < 0 {
		return fmt.Errorf("%w: negative grace period", ErrInvalidOption)
	}
	if !s.stored(clientID) {
		return notFound("confidential client")
	}
	return nil
}

func (c change[S]) rotateClientSecret(ctx context.Context, clientID string, grace time.Duration) (string, error) {
	s := c.s
	secret, digest, err := s.newSecret(s.fmtSecret)
	if err != nil {
		return "", err
	}
	cl, err := c.st.Client(ctx, clientID)
	if err != nil {
		return "", fmt.Errorf("get client: %w", err)
	}
	if !s.needsSecret(clientID, cl) {
		return "", notFound("confidential client")
	}
	var oldExpiresAt time.Time
	if grace > 0 {
		oldExpiresAt = s.now().Add(grace)
	}
	if err := c.secrets.RotateClientSecret(ctx, clientID, digest, oldExpiresAt); err != nil {
		return "", err
	}
	if err := c.changed(ctx, Event{Type: EventClientSecretRotated, ClientID: clientID}); err != nil {
		return "", err
	}
	return secret, nil
}

// checkRegisteredSecret reports whether secret authenticates c, a
// confidential client registered at run time.
func (s *Server[S]) checkRegisteredSecret(c Client, secret string) bool {
	grace := s.now().Before(c.OldSecretExpiresAt)
	match := 0
	// Any secret is hashed, whatever its form: an imported client may have
	// one in another. It may be stored under an older hashing key; compare
	// every candidate, so that timing does not say which one matched.
	digests, err := s.hasher.Digests(secret)
	if err != nil {
		return false
	}
	for _, d := range digests {
		match |= subtle.ConstantTimeCompare(d, c.SecretDigest)
		if grace {
			match |= subtle.ConstantTimeCompare(d, c.OldSecretDigest)
		}
	}
	return match == 1
}

// throttle runs a client secret check under the persistent backoff of the
// client and the address. An id of "" means there is no confidential client to
// check: the failure counts under two keys of the address only, neither of
// which a confidential client checks. So made-up IDs cost the same store steps
// without adding a key per ID or locking real clients out.
func (s *Server[S]) throttle(ctx context.Context, ip, id string, check func() (bool, error)) *Error {
	addr := ratelimit.IPKey(ip)
	var own string
	shared := "oauth-ip:" + addr
	switch {
	case id == "":
		own, shared = "oauth-unknown:"+addr, "oauth-ip-unknown:"+addr
	case s.cfg.authByAddress:
		own = "oauth-client-ip:" + addr + " " + id
	default:
		own = clientKey(id)
	}
	att, err := s.cfg.limits.ClientAuth.Attempt(ctx, own, shared)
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
	_ = att.Succeed(done, own)
	return nil
}
