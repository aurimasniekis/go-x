package oauthclient

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"

	"github.com/aurimasniekis/go-x/backoff"
)

// Connect starts the authorization code flow with PKCE (S256) for owner and
// returns the provider URL to send the user to. opts add parameters such as
// oauth2.AccessTypeOffline or a "prompt".
//
// owner must be the signed-in user of the request: [Manager.Callback] only
// accepts the state back for the same owner. An existing connection keeps
// working until the callback succeeds.
//
// It returns an error wrapping [ErrInvalidOption] for an empty owner, or a
// store or sealer error.
func (m *Manager) Connect(ctx context.Context, owner string, opts ...oauth2.AuthCodeOption) (string, error) {
	if owner == "" {
		return "", fmt.Errorf("%w: empty owner", ErrInvalidOption)
	}
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	sealed, err := m.seal(kindVerifier, owner, verifier)
	if err != nil {
		return "", err
	}
	now := m.clock.Now()
	digest := sha256.Sum256([]byte(state))
	err = m.store.PutFlow(ctx, Flow{
		StateDigest: digest[:], Provider: m.provider, Owner: owner, Verifier: sealed,
		CreatedAt: now, ExpiresAt: now.Add(m.flowLifetime),
	})
	if err != nil {
		return "", fmt.Errorf("oauthclient: connect: %w", err)
	}
	all := append(append([]oauth2.AuthCodeOption{}, opts...), oauth2.S256ChallengeOption(verifier))
	return m.oauth.AuthCodeURL(state, all...), nil
}

// Callback finishes the flow with the query of the provider's redirect:
// it checks the state, exchanges the code and stores the tokens, replacing
// any earlier connection of owner and clearing [StateReauthRequired]. owner
// is the signed-in user of the callback request.
//
// The state works once, whatever the outcome, and nothing but success
// changes the account. It returns an error wrapping [ErrInvalidState], an
// *[AuthorizationError] when the provider reports one (the user denied
// access), a *[TokenError] when the code exchange is refused, or the error
// of the network, the store or the sealer.
func (m *Manager) Callback(ctx context.Context, owner string, query url.Values) (Account, error) {
	state := query.Get("state")
	if owner == "" || state == "" {
		return Account{}, ErrInvalidState
	}
	unlock, err := m.lock(ctx, owner)
	if err != nil {
		return Account{}, err
	}
	defer unlock()

	digest := sha256.Sum256([]byte(state))
	flow, err := m.store.TakeFlow(ctx, m.provider, digest[:])
	if err != nil {
		return Account{}, fmt.Errorf("oauthclient: callback: %w", err)
	}
	if flow.Owner != owner || !m.clock.Now().Before(flow.ExpiresAt) {
		return Account{}, ErrInvalidState
	}
	if e := query.Get("error"); e != "" || query.Get("code") == "" {
		code := errorCode(e)
		if code == "" {
			code = "invalid_response"
		}
		return Account{}, &AuthorizationError{Code: code}
	}
	verifier, err := m.open(kindVerifier, owner, flow.Verifier)
	if err != nil {
		return Account{}, err
	}
	tok, err := m.oauth.Exchange(m.httpContext(ctx), query.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		return Account{}, providerError("exchange", err)
	}

	now := m.clock.Now()
	rec := Record{
		Provider: m.provider, Owner: owner, Rev: rand.Text(),
		Scopes: m.oauth.Scopes, ConnectedAt: now,
	}
	if err := m.apply(&rec, tok); err != nil {
		return Account{}, err
	}
	// The code is spent: store the tokens even if the request is gone.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout)
	defer cancel()
	if err := m.store.Put(sctx, rec); err != nil {
		return Account{}, fmt.Errorf("oauthclient: callback: %w", err)
	}
	m.forget(owner)
	return account(rec), nil
}

// Disconnect deletes owner's account and pending flows, then revokes the
// refresh token (or else the access token) if [WithRevocationURL] is set.
//
// It returns an error wrapping [ErrNotConnected] if there is no account, or
// a store error, in which case nothing was removed. An error wrapping
// [ErrRevoke] means the account is gone locally but the token may still be
// valid at the provider.
func (m *Manager) Disconnect(ctx context.Context, owner string) error {
	unlock, err := m.lock(ctx, owner)
	if err != nil {
		return err
	}
	defer unlock()

	rec, err := m.store.Get(ctx, m.provider, owner)
	if err != nil {
		if errors.Is(err, ErrNotConnected) {
			m.forget(owner)
			if derr := m.store.Delete(ctx, m.provider, owner); derr != nil {
				err = derr
			}
		}
		return fmt.Errorf("oauthclient: disconnect: %w", err)
	}
	if u, ok := m.pending(owner); ok && u.base == rec.Rev {
		rec = u.rec
	}
	if err := m.store.Delete(ctx, m.provider, owner); err != nil {
		return fmt.Errorf("oauthclient: disconnect: %w", err)
	}
	m.forget(owner)
	if m.revocationURL == "" {
		return nil
	}
	if err := m.revoke(ctx, rec); err != nil {
		return fmt.Errorf("%w: %w", ErrRevoke, err)
	}
	return nil
}

// revoke implements RFC 7009.
func (m *Manager) revoke(ctx context.Context, rec Record) error {
	hint, sealed, kind := "refresh_token", rec.RefreshToken, kindRefresh
	if len(sealed) == 0 {
		hint, sealed, kind = "access_token", rec.AccessToken, kindAccess
	}
	token, err := m.open(kind, rec.Owner, sealed)
	if err != nil || token == "" {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout)
	defer cancel()
	return m.retryLoop(ctx, func(ctx context.Context) error {
		form := url.Values{"token": {token}, "token_type_hint": {hint}}
		inHeader := m.oauth.Endpoint.AuthStyle == oauth2.AuthStyleInHeader
		if !inHeader {
			form.Set("client_id", m.oauth.ClientID)
			if m.oauth.ClientSecret != "" {
				form.Set("client_secret", m.oauth.ClientSecret)
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.revocationURL, strings.NewReader(form.Encode()))
		if err != nil {
			return backoff.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if inHeader {
			req.SetBasicAuth(url.QueryEscape(m.oauth.ClientID), url.QueryEscape(m.oauth.ClientSecret))
		}
		resp, err := m.http.Do(req)
		if err != nil {
			return fmt.Errorf("oauthclient: revoke: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode/100 == 2 {
			return nil
		}
		terr := &TokenError{Op: "revoke", StatusCode: resp.StatusCode}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			return terr
		}
		return backoff.Permanent(terr)
	})
}
