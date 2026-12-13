package oidc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

const (
	maxStateLen   = 256
	maxCodeLen    = 4096
	maxBindingLen = 256
	maxErrCodeLen = 64
)

// Client runs the OpenID Connect Authorization Code flow with PKCE for any
// number of providers: [Client.Start] builds the redirect to the provider,
// [Client.Callback] completes the login. Create it once with [NewClient];
// providers are passed on every call, so their configuration can live in
// your own storage.
//
// A Client is safe for concurrent use. The zero value is not usable.
type Client struct {
	store StateStore
	cfg   config

	mu      sync.Mutex
	remotes map[string]*remote
}

// NewClient returns a Client that keeps pending flows in store. A nil store
// is a programmer error reported, not panicked on: every method of the
// returned Client then fails with [ErrNoStore]. Options are
// documented on their functions; every default is hardened: https only, no
// private networks, endpoints on the issuer's site, RS256, ES256 and EdDSA
// only, PKCE always.
func NewClient(store StateStore, opts ...Option) *Client {
	cfg := config{
		stateTTL:     DefaultStateTTL,
		skew:         DefaultSkew,
		minRefetch:   DefaultJWKSMinRefetch,
		discoveryTTL: DefaultDiscoveryTTL,
		algs:         []string{"RS256", "ES256", "EdDSA"},
		now:          time.Now,
		rand:         rand.Reader,
	}
	for _, o := range opts {
		o(&cfg)
	}
	return &Client{store: store, cfg: cfg, remotes: make(map[string]*remote)}
}

func (c *Client) now() time.Time { return c.cfg.now().UTC() }

func (c *Client) logger() *slog.Logger {
	if c.cfg.logger != nil {
		return c.cfg.logger
	}
	return slog.New(slog.DiscardHandler)
}

// Forget drops the cached discovery and keys of a provider. Changing
// [Provider.Version] has the same effect; call Forget after deleting a
// provider.
func (c *Client) Forget(providerID string) {
	c.mu.Lock()
	r := c.remotes[providerID]
	delete(c.remotes, providerID)
	c.mu.Unlock()
	if r != nil {
		r.http.CloseIdleConnections()
	}
}

// digest returns the namespaced digest of a flow secret: HMAC-SHA-256 with
// the configured key, or SHA-256 without one. kind separates the uses.
func (c *Client) digest(kind string, value []byte) []byte {
	var h interface {
		io.Writer
		Sum([]byte) []byte
	}
	if len(c.cfg.key) > 0 {
		h = hmac.New(sha256.New, c.cfg.key)
	} else {
		h = sha256.New()
	}
	_, _ = fmt.Fprintf(h, "oidc\x00%d:%s\x00%s\x00", len(c.cfg.namespace), c.cfg.namespace, kind)
	_, _ = h.Write(value)
	return h.Sum(nil)
}

func (c *Client) token(n int) (string, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(c.cfg.rand, b); err != nil {
		return "", fmt.Errorf("oidc: random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (c *Client) verifierAAD(providerID string, stateDigest []byte) []byte {
	return slices.Concat([]byte("oidc-verifier\x00"), c.digest("aad", []byte(providerID)), stateDigest)
}

// StartInput describes the flow to start.
type StartInput struct {
	// Purpose labels the flow, for example "login", "link" or "reauth". It
	// comes back unchanged in [Result.Purpose].
	Purpose string
	// ReturnTo is where to send the user afterwards. It is reduced by
	// [SanitizeReturnTo] to a local path.
	ReturnTo string
	// UserID and SessionID bind a link or re-authentication flow to the
	// signed-in user and session that started it. They come back in the
	// [Result]; check them against the current session.
	UserID, SessionID string
	// RedirectURI overrides the client's redirect URI for this flow.
	RedirectURI string
	// Reauth asks the provider to authenticate the user again
	// (prompt=login, max_age=0) and makes [Client.Callback] require a fresh
	// auth_time. ([Provider.ACRValues] are enforced on every flow, not only
	// this one.)
	Reauth bool
}

// StartResult is what to do next after [Client.Start].
type StartResult struct {
	// RedirectURL is the provider's authorization URL to send the browser to.
	RedirectURL string
	// Binding is a random value to set as a cookie on the user's browser
	// (HttpOnly, Secure, SameSite=Lax, Path covering the callback, expiring
	// at ExpiresAt). Pass the cookie back in [CallbackInput.Binding].
	Binding string
	// ExpiresAt is when the flow stops being valid.
	ExpiresAt time.Time
}

// Start begins an authorization code flow with PKCE (S256) at the provider.
// It fetches discovery when needed, stores the flow's state, nonce and
// binding as digests and the verifier sealed (when a [Sealer] is configured),
// and returns the URL to
// redirect the user to and the binding cookie value.
//
// It returns an error wrapping [ErrInvalidProvider] or
// [ErrProviderUnavailable] for provider problems and a plain error for an
// unusable redirect URI or a store or random-source failure.
func (c *Client) Start(ctx context.Context, p Provider, in StartInput) (*StartResult, error) {
	if c.store == nil {
		return nil, ErrNoStore
	}
	redirect := cmpOr(in.RedirectURI, c.cfg.redirectURI)
	if err := checkRedirectURI(redirect); err != nil {
		return nil, err
	}
	r, err := c.remoteFor(p)
	if err != nil {
		return nil, err
	}
	doc, err := c.document(ctx, r, p)
	if err != nil {
		return nil, err
	}

	state, err := c.token(32)
	if err != nil {
		return nil, err
	}
	nonce, err := c.token(32)
	if err != nil {
		return nil, err
	}
	binding, err := c.token(32)
	if err != nil {
		return nil, err
	}
	verifier, err := c.token(32) // 43 unreserved characters, as RFC 7636 requires
	if err != nil {
		return nil, err
	}
	now := c.now()
	fs := FlowState{
		StateDigest:   c.digest("state", []byte(state)),
		NonceDigest:   c.digest("nonce", []byte(nonce)),
		BindingDigest: c.digest("binding", []byte(binding)),
		Verifier:      []byte(verifier),
		ProviderID:    p.ID,
		Purpose:       in.Purpose,
		ReturnTo:      SanitizeReturnTo(in.ReturnTo),
		UserID:        in.UserID,
		SessionID:     in.SessionID,
		RedirectURI:   redirect,
		Reauth:        in.Reauth,
		StartedAt:     now,
		ExpiresAt:     now.Add(c.cfg.stateTTL),
	}
	if c.cfg.sealer != nil {
		fs.Verifier, err = c.cfg.sealer.Seal(c.verifierAAD(p.ID, fs.StateDigest), fs.Verifier)
		if err != nil {
			return nil, errSeal
		}
	}
	if err := c.store.Put(ctx, fs); err != nil {
		return nil, fmt.Errorf("oidc: store flow state: %w", err)
	}

	cfg := c.oauthConfig(p, doc, redirect)
	opts := []oauth2.AuthCodeOption{
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.SetAuthURLParam("response_mode", "query"),
	}
	if in.Reauth {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	if len(p.ACRValues) > 0 {
		opts = append(opts, oauth2.SetAuthURLParam("acr_values", strings.Join(p.ACRValues, " ")))
	}
	return &StartResult{
		RedirectURL: cfg.AuthCodeURL(state, opts...),
		Binding:     binding,
		ExpiresAt:   fs.ExpiresAt,
	}, nil
}

func (c *Client) oauthConfig(p Provider, doc *discovery, redirect string) *oauth2.Config {
	style := oauth2.AuthStyleInHeader
	if len(doc.TokenAuthMethods) > 0 && !slices.Contains(doc.TokenAuthMethods, "client_secret_basic") &&
		slices.Contains(doc.TokenAuthMethods, "client_secret_post") {
		style = oauth2.AuthStyleInParams
	}
	return &oauth2.Config{
		ClientID:     p.ClientID,
		ClientSecret: p.ClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   doc.AuthorizationEndpoint,
			TokenURL:  doc.TokenEndpoint,
			AuthStyle: style,
		},
		RedirectURL: redirect,
		Scopes:      p.scopes(),
	}
}

func checkRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return errRedirectURI
	}
	switch u.Scheme {
	case "https":
	case "http":
		if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errRedirectURI
		}
	default:
		return errRedirectURI
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// CallbackInput carries what the browser brought back to the callback
// endpoint.
type CallbackInput struct {
	// State is the "state" query parameter.
	State string
	// Code is the "code" query parameter.
	Code string
	// Binding is the value of the binding cookie set from
	// [StartResult.Binding].
	Binding string
	// Issuer is the "iss" query parameter (RFC 9207), when the provider
	// sends one; it is checked against the provider's issuer.
	Issuer string
	// Error and ErrorDescription are the provider's "error" and
	// "error_description" parameters. Set Error when present; the
	// description is ignored and never included in errors.
	Error, ErrorDescription string
}

// Result is a completed login.
type Result struct {
	// Claims are the verified identity claims.
	Claims Claims
	// ProviderID is the [Provider.ID] the flow ran against.
	ProviderID string
	// Purpose, ReturnTo, UserID and SessionID are the values given to
	// [Client.Start]; ReturnTo is already sanitized.
	Purpose, ReturnTo, UserID, SessionID string
	// Reauth reports a flow started with [StartInput.Reauth], whose fresh
	// authentication has been verified.
	Reauth bool
	// IDToken is the raw ID token, to keep as the id_token_hint for
	// [Client.LogoutURL]. It is a credential: do not log it.
	IDToken string
}

// Callback completes a flow: it consumes the state (single use, whatever
// happens next), checks the browser binding, exchanges the code with the
// PKCE verifier, verifies the ID token and extracts the claims.
//
// Errors wrap [ErrInvalidState] (unknown, reused or expired state, wrong
// binding, wrong issuer parameter, missing code), [ErrAuthorizationFailed]
// (the provider reported an error), [ErrProviderUnavailable] (discovery,
// key set or token endpoint unreachable or refused by policy),
// [ErrExchangeFailed] (the provider refused the code), [ErrTokenValidation]
// or [ErrStepUpFailed]. Messages never include tokens, codes or secrets.
func (c *Client) Callback(ctx context.Context, p Provider, in CallbackInput) (*Result, error) {
	if c.store == nil {
		return nil, ErrNoStore
	}
	if in.State == "" || len(in.State) > maxStateLen || len(in.Code) > maxCodeLen ||
		len(in.Binding) > maxBindingLen || len(in.Error) > maxErrCodeLen*4 {
		return nil, fmt.Errorf("%w: malformed callback", ErrInvalidState)
	}
	digest := c.digest("state", []byte(in.State))
	fs, err := c.store.Take(ctx, digest)
	if err != nil {
		if errors.Is(err, ErrStateNotFound) {
			return nil, ErrInvalidState
		}
		return nil, fmt.Errorf("oidc: take flow state: %w", err)
	}
	now := c.now()
	switch {
	case now.After(fs.ExpiresAt):
		return nil, fmt.Errorf("%w: expired", ErrInvalidState)
	case fs.ProviderID != p.ID:
		return nil, fmt.Errorf("%w: provider mismatch", ErrInvalidState)
	case in.Binding == "" || subtle.ConstantTimeCompare(c.digest("binding", []byte(in.Binding)), fs.BindingDigest) != 1:
		return nil, fmt.Errorf("%w: browser binding", ErrInvalidState)
	case in.Issuer != "" && in.Issuer != p.Issuer:
		return nil, fmt.Errorf("%w: issuer parameter", ErrInvalidState)
	}
	if in.Error != "" {
		return nil, fmt.Errorf("%w: %s", ErrAuthorizationFailed, safeCode(in.Error))
	}
	if in.Code == "" {
		return nil, fmt.Errorf("%w: missing code", ErrInvalidState)
	}

	r, err := c.remoteFor(p)
	if err != nil {
		return nil, err
	}
	verifier := fs.Verifier
	if c.cfg.sealer != nil {
		verifier, err = c.cfg.sealer.Open(c.verifierAAD(p.ID, fs.StateDigest), verifier)
		if err != nil {
			return nil, fmt.Errorf("%w: verifier cannot be opened", ErrInvalidState)
		}
	}

	doc, err := c.document(ctx, r, p)
	if err != nil {
		return nil, err
	}
	if doc.IssParamSupported && in.Issuer == "" {
		return nil, fmt.Errorf("%w: missing issuer parameter", ErrInvalidState)
	}
	cfg := c.oauthConfig(p, doc, fs.RedirectURI)
	tok, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, r.http), in.Code, oauth2.VerifierOption(string(verifier)))
	if err != nil {
		return nil, exchangeError(ctx, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, fmt.Errorf("%w: no id token", ErrExchangeFailed)
	}
	alg, m, err := c.parseToken(func(kid string) ([]jose.JSONWebKey, error) {
		return c.keysFor(ctx, r, p, doc, kid)
	}, raw)
	if err != nil {
		return nil, err
	}
	if err := c.checkClaims(m, p, fs, alg, tok.AccessToken); err != nil {
		return nil, err
	}
	cl := claimsFrom(m, p.groupsClaim())
	if err := c.checkStepUp(cl, p, fs); err != nil {
		return nil, err
	}
	return &Result{
		Claims:     cl,
		ProviderID: p.ID,
		Purpose:    fs.Purpose,
		ReturnTo:   fs.ReturnTo,
		UserID:     fs.UserID,
		SessionID:  fs.SessionID,
		Reauth:     fs.Reauth,
		IDToken:    raw,
	}, nil
}

// exchangeError turns an oauth2 failure into a sentinel error without the
// response body or request URL.
func exchangeError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("oidc: code exchange: %w", ctx.Err())
	}
	if re, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
		return fmt.Errorf("%w: status %d %s", ErrExchangeFailed, re.Response.StatusCode, safeCode(re.ErrorCode))
	}
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	return fmt.Errorf("%w: token endpoint: %w", ErrProviderUnavailable, err)
}

// safeCode keeps an OAuth error code printable and short.
func safeCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= maxErrCodeLen {
			break
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// LogoutURL builds the RP-initiated logout URL for the provider's
// end_session_endpoint, with id_token_hint, client_id and, when given,
// post_logout_redirect_uri (which must be registered with the provider).
// idTokenHint is usually [Result.IDToken]; it may be empty.
//
// It returns [ErrLogoutUnsupported] when the provider advertises no end
// session endpoint, and errors wrapping [ErrInvalidProvider] or
// [ErrProviderUnavailable] otherwise.
func (c *Client) LogoutURL(ctx context.Context, p Provider, idTokenHint, postLogoutRedirect string) (string, error) {
	if c.store == nil {
		return "", ErrNoStore
	}
	r, err := c.remoteFor(p)
	if err != nil {
		return "", err
	}
	doc, err := c.document(ctx, r, p)
	if err != nil {
		return "", err
	}
	if doc.EndSessionEndpoint == "" {
		return "", ErrLogoutUnsupported
	}
	u, err := url.Parse(doc.EndSessionEndpoint)
	if err != nil {
		return "", fmt.Errorf("%w: end session endpoint", ErrProviderUnavailable)
	}
	q := u.Query()
	q.Set("client_id", p.ClientID)
	if idTokenHint != "" {
		q.Set("id_token_hint", idTokenHint)
	}
	if postLogoutRedirect != "" {
		q.Set("post_logout_redirect_uri", postLogoutRedirect)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
