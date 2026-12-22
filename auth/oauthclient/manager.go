package oauthclient

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/keyring"
)

// Sealer encrypts tokens and PKCE verifiers before they reach the [Store].
// aad binds a ciphertext to its record; Open must fail for any other aad.
// keyring.Sealer implements it. Implementations must be safe for concurrent
// use.
type Sealer interface {
	// Seal returns the encryption of plaintext, authenticated with aad.
	Seal(aad, plaintext []byte) ([]byte, error)
	// Open reverses Seal.
	Open(aad, sealed []byte) ([]byte, error)
}

// Account describes a connected account without its tokens.
type Account struct {
	// Provider and Owner identify the account.
	Provider, Owner string
	// State is the account's state.
	State State
	// ReauthReason says why State is [StateReauthRequired]: the provider's
	// error code, "no_refresh_token" or "refresh_rejected".
	ReauthReason string
	// Scopes are the granted scopes, or the requested ones when the provider
	// does not report them.
	Scopes []string
	// ExpiresAt is when the current access token expires; zero when it does
	// not or there is none.
	ExpiresAt time.Time
	// ConnectedAt is when the account was last connected.
	ConnectedAt time.Time
	// UpdatedAt is when the record was last written.
	UpdatedAt time.Time
}

func account(r Record) Account {
	return Account{
		Provider: r.Provider, Owner: r.Owner, State: r.State, ReauthReason: r.ReauthReason,
		Scopes: slices.Clone(r.Scopes), ExpiresAt: r.ExpiresAt, ConnectedAt: r.ConnectedAt, UpdatedAt: r.UpdatedAt,
	}
}

// Manager connects the accounts of one provider and hands out their access
// tokens, one account per owner. An owner is the application's own ID of a
// user or tenant.
//
// Refreshes are single-flight: concurrent calls for one owner share one
// request to the token endpoint. That holds within one Manager; run one per
// provider and database (see the storage guide for several processes).
//
// Create a Manager with [New]; the zero value is not usable. It is safe for
// concurrent use and starts no goroutines.
type Manager struct {
	config
	oauth  oauth2.Config
	store  Store
	sealer Sealer

	mu      sync.Mutex
	locks   map[string]*ownerLock
	flights map[string]*flight
	// unsaved holds records the store refused to take, such as a rotated
	// refresh token. They are written before anything else is done with the
	// account, so the replaced token is never used again.
	unsaved map[string]unsavedRecord
}

type ownerLock struct {
	ch   chan struct{}
	refs int
}

type flight struct {
	done chan struct{}
	tok  *oauth2.Token
	err  error
}

type unsavedRecord struct {
	rec  Record
	base string
}

var errIncomplete = errors.New("oauthclient: refresh did not complete")

// New returns a Manager for the provider described by cfg, which needs
// ClientID, Endpoint.AuthURL and Endpoint.TokenURL, and for [Manager.Connect]
// usually RedirectURL. cfg is copied. An unset Endpoint.AuthStyle becomes
// oauth2.AuthStyleInHeader with a client secret and oauth2.AuthStyleInParams
// without one: the library never probes the style, which would send a
// refresh token twice.
//
// New returns an error wrapping [ErrInvalidOption] for a missing argument,
// an invalid option or a sealer that cannot seal.
func New(cfg *oauth2.Config, store Store, sealer Sealer, opts ...Option) (*Manager, error) {
	if cfg == nil || store == nil || sealer == nil {
		return nil, fmt.Errorf("%w: nil config, store or sealer", ErrInvalidOption)
	}
	if cfg.ClientID == "" || cfg.Endpoint.AuthURL == "" || cfg.Endpoint.TokenURL == "" {
		return nil, fmt.Errorf("%w: client ID, authorization URL and token URL are required", ErrInvalidOption)
	}
	c := config{
		provider: DefaultProvider, clock: clock.System(), leeway: DefaultLeeway, lifetime: DefaultLifetime,
		timeout: DefaultTimeout, flowLifetime: DefaultFlowLifetime, attempts: DefaultMaxAttempts,
		retry: DefaultRetryPolicy(), needsReauth: IsInvalidGrant,
	}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	if c.provider == "" || c.clock == nil || c.leeway < 0 || c.lifetime <= 0 || c.timeout <= 0 ||
		c.flowLifetime <= 0 || c.attempts < 1 {
		return nil, fmt.Errorf("%w: option out of range", ErrInvalidOption)
	}
	if err := c.retry.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	if c.logger == nil {
		c.logger = slog.New(slog.DiscardHandler)
	}
	c.http = noRedirect(c.http)

	oc := *cfg
	oc.Scopes = slices.Clone(cfg.Scopes)
	if oc.Endpoint.AuthStyle == oauth2.AuthStyleAutoDetect {
		oc.Endpoint.AuthStyle = oauth2.AuthStyleInHeader
		if oc.ClientSecret == "" {
			oc.Endpoint.AuthStyle = oauth2.AuthStyleInParams
		}
	}
	if _, err := sealer.Seal(keyring.AAD("oauthclient", "probe"), []byte("probe")); err != nil {
		return nil, fmt.Errorf("%w: sealer: %w", ErrInvalidOption, err)
	}
	return &Manager{
		config: c, oauth: oc, store: store, sealer: sealer,
		locks: map[string]*ownerLock{}, flights: map[string]*flight{}, unsaved: map[string]unsavedRecord{},
	}, nil
}

func noRedirect(hc *http.Client) *http.Client {
	if hc == nil {
		hc = &http.Client{Timeout: DefaultTimeout}
	}
	if hc.CheckRedirect != nil {
		return hc
	}
	cp := *hc
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// Token returns a valid access token of owner, refreshing it first when it
// expires within the leeway. The result carries no refresh token.
//
// A refresh is run by the first caller that needs it and shared by the
// others. That caller finishes it even if its context is canceled, bounded
// by [WithTimeout], so that a rotated refresh token is never lost; the
// others return when their context ends. When a refresh fails for a
// transient reason and the old access token has not yet expired, that token
// is returned.
//
// It returns an error wrapping [ErrNotConnected] or [ErrReauthRequired], a
// *[TokenError] for a provider error response, or the error of the network,
// the store or the sealer.
func (m *Manager) Token(ctx context.Context, owner string) (*oauth2.Token, error) {
	return m.token(ctx, owner, "")
}

// Refresh is [Manager.Token] for an access token the API has rejected (HTTP
// 401): if stale is still the current access token, a new one is fetched,
// otherwise the current one is returned, so many failing requests cause one
// refresh. It returns the same errors as Token.
func (m *Manager) Refresh(ctx context.Context, owner, stale string) (*oauth2.Token, error) {
	return m.token(ctx, owner, stale)
}

// Account returns the state of owner's account. It returns an error wrapping
// [ErrNotConnected] or a store error.
func (m *Manager) Account(ctx context.Context, owner string) (Account, error) {
	rec, err := m.store.Get(ctx, m.provider, owner)
	if err != nil {
		return Account{}, fmt.Errorf("oauthclient: account: %w", err)
	}
	if u, ok := m.pending(owner); ok && u.base == rec.Rev {
		rec = u.rec
	}
	return account(rec), nil
}

func (m *Manager) token(ctx context.Context, owner, stale string) (*oauth2.Token, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("oauthclient: token: %w", err)
		}
		tok, ok, err := m.cached(ctx, owner, stale)
		if err != nil {
			return nil, err
		}
		if ok {
			return tok, nil
		}

		m.mu.Lock()
		f := m.flights[owner]
		leader := f == nil
		if leader {
			f = &flight{done: make(chan struct{}), err: errIncomplete}
			m.flights[owner] = f
		}
		m.mu.Unlock()

		if leader {
			m.lead(ctx, owner, stale, f)
		} else {
			select {
			case <-f.done:
			case <-ctx.Done():
				return nil, fmt.Errorf("oauthclient: token: %w", ctx.Err())
			}
		}
		if f.err != nil {
			return nil, f.err
		}
		// A follower may have joined a flight that did not have to refresh.
		if !leader && stale != "" && f.tok.AccessToken == stale {
			continue
		}
		cp := *f.tok
		return &cp, nil
	}
}

// cached returns the stored access token if it can be used as it is, without
// taking the owner's lock, and false if a refresh or a write is due.
func (m *Manager) cached(ctx context.Context, owner, stale string) (*oauth2.Token, bool, error) {
	if _, ok := m.pending(owner); ok {
		return nil, false, nil
	}
	rec, err := m.store.Get(ctx, m.provider, owner)
	if err != nil {
		return nil, false, fmt.Errorf("oauthclient: token: %w", err)
	}
	if rec.State == StateReauthRequired {
		return nil, false, ErrReauthRequired
	}
	access, err := m.open(kindAccess, owner, rec.AccessToken)
	if err != nil {
		return nil, false, err
	}
	if access == "" || access == stale || !m.fresh(rec) {
		return nil, false, nil
	}
	return bearer(rec, access), true, nil
}

func (m *Manager) lead(ctx context.Context, owner, stale string, f *flight) {
	defer func() {
		m.mu.Lock()
		delete(m.flights, owner)
		m.mu.Unlock()
		close(f.done)
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout)
	defer cancel()
	unlock, err := m.lock(ctx, owner)
	if err != nil {
		f.err = err
		return
	}
	defer unlock()
	f.tok, f.err = m.refresh(ctx, owner, stale)
}

// maxConflicts is how often a refresh starts over because another process
// changed the record under it.
const maxConflicts = 3

// refresh runs under the owner's lock.
func (m *Manager) refresh(ctx context.Context, owner, stale string) (*oauth2.Token, error) {
	for range maxConflicts {
		tok, err := m.refreshOnce(ctx, owner, stale)
		if !errors.Is(err, errRetryConflict) {
			return tok, err
		}
	}
	return nil, fmt.Errorf("oauthclient: refresh: %w", ErrConflict)
}

var errRetryConflict = errors.New("record changed during refresh")

func (m *Manager) refreshOnce(ctx context.Context, owner, stale string) (*oauth2.Token, error) {
	rec, err := m.current(ctx, owner)
	if err != nil {
		return nil, err
	}
	if rec.State == StateReauthRequired {
		return nil, ErrReauthRequired
	}
	access, err := m.open(kindAccess, owner, rec.AccessToken)
	if err != nil {
		return nil, err
	}
	rejected := access == "" || access == stale
	if !rejected && m.fresh(rec) {
		return bearer(rec, access), nil
	}
	usable := !rejected && !m.expired(rec)
	refreshToken, err := m.open(kindRefresh, owner, rec.RefreshToken)
	if err != nil {
		return nil, err
	}
	if refreshToken == "" {
		if usable {
			return bearer(rec, access), nil
		}
		return nil, m.requireReauth(ctx, rec, "no_refresh_token", ErrReauthRequired)
	}

	nt, err := m.fetch(ctx, refreshToken)
	if err != nil {
		perr := providerError("refresh", err)
		if m.needsReauth(err) {
			code := "refresh_rejected"
			if te, ok := errors.AsType[*TokenError](perr); ok && te.Code != "" {
				code = te.Code
			}
			return nil, m.requireReauth(ctx, rec, code, fmt.Errorf("%w: %w", ErrReauthRequired, perr))
		}
		m.logger.WarnContext(ctx, "oauthclient: refresh failed", "provider", m.provider, "owner", owner, "error", perr)
		if usable {
			return bearer(rec, access), nil
		}
		return nil, perr
	}

	next := rec
	if err := m.apply(&next, nt); err != nil {
		return nil, err
	}
	if err := m.save(ctx, next, rec.Rev); err != nil {
		return nil, err
	}
	return bearer(next, nt.AccessToken), nil
}

// requireReauth marks the account and returns cause, or a request to start
// over when the record changed meanwhile.
func (m *Manager) requireReauth(ctx context.Context, rec Record, reason string, cause error) error {
	next := rec
	next.State, next.ReauthReason = StateReauthRequired, reason
	next.AccessToken, next.ExpiresAt = nil, time.Time{}
	next.UpdatedAt = m.clock.Now()
	err := m.save(ctx, next, rec.Rev)
	if errors.Is(err, errRetryConflict) {
		return err
	}
	m.logger.WarnContext(ctx, "oauthclient: account needs reconnecting",
		"provider", m.provider, "owner", rec.Owner, "reason", reason)
	if err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// apply puts the tokens of a token response into rec. A response without a
// refresh token leaves the stored one.
func (m *Manager) apply(rec *Record, t *oauth2.Token) error {
	now := m.clock.Now()
	var err error
	if rec.AccessToken, err = m.seal(kindAccess, rec.Owner, t.AccessToken); err != nil {
		return err
	}
	if t.RefreshToken != "" {
		if rec.RefreshToken, err = m.seal(kindRefresh, rec.Owner, t.RefreshToken); err != nil {
			return err
		}
	}
	rec.State, rec.ReauthReason = StateConnected, ""
	rec.TokenType = t.Type()
	if s, ok := t.Extra("scope").(string); ok && s != "" {
		rec.Scopes = strings.Fields(s)
	}
	switch {
	case t.ExpiresIn > 0:
		// Clamped so that a huge value cannot overflow.
		rec.ExpiresAt = now.Add(time.Duration(min(t.ExpiresIn, 10*365*24*3600)) * time.Second)
	case !t.Expiry.IsZero():
		rec.ExpiresAt = t.Expiry
	case len(rec.RefreshToken) > 0:
		rec.ExpiresAt = now.Add(m.lifetime)
	default:
		rec.ExpiresAt = time.Time{}
	}
	rec.UpdatedAt = now
	return nil
}

// current reads the record under the owner's lock, first writing an earlier
// change the store did not take.
func (m *Manager) current(ctx context.Context, owner string) (Record, error) {
	rec, err := m.store.Get(ctx, m.provider, owner)
	if errors.Is(err, ErrNotConnected) {
		m.forget(owner)
	}
	if err != nil {
		return Record{}, fmt.Errorf("oauthclient: token: %w", err)
	}
	u, ok := m.pending(owner)
	if !ok {
		return rec, nil
	}
	if rec.Rev != u.base {
		// Written after all, or replaced by a new connection.
		m.forget(owner)
		return rec, nil
	}
	if err := m.persist(ctx, u.rec, u.base); err != nil {
		return Record{}, err
	}
	return u.rec, nil
}

// save writes rec over the record with revision base.
func (m *Manager) save(ctx context.Context, rec Record, base string) error {
	rec.Rev = rand.Text()
	return m.persist(ctx, rec, base)
}

// persist retries the write and, if the store keeps failing, remembers the
// record for [Manager.current].
func (m *Manager) persist(ctx context.Context, rec Record, base string) error {
	// The provider may already have replaced the old token: finish the write
	// even if the refresh used up its time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout)
	defer cancel()
	err := m.retryLoop(ctx, func(ctx context.Context) error {
		err := m.store.Replace(ctx, rec, base)
		if errors.Is(err, ErrConflict) {
			// An earlier attempt may have committed despite its error.
			if cur, gerr := m.store.Get(ctx, rec.Provider, rec.Owner); gerr == nil && cur.Rev == rec.Rev {
				return nil
			}
			return backoff.Permanent(err)
		}
		return err
	})
	switch {
	case err == nil:
		m.forget(rec.Owner)
		return nil
	case errors.Is(err, ErrConflict):
		m.forget(rec.Owner)
		return errRetryConflict
	default:
		m.mu.Lock()
		m.unsaved[rec.Owner] = unsavedRecord{rec: rec, base: base}
		m.mu.Unlock()
		return fmt.Errorf("oauthclient: save tokens: %w", err)
	}
}

func (m *Manager) retryLoop(ctx context.Context, fn func(context.Context) error) error {
	return backoff.Retry(ctx, m.retry, fn,
		backoff.WithMaxAttempts(m.attempts),
		backoff.WithAfter(m.clock.After),
		backoff.WithMaxRequestedDelay(cmp.Or(m.retry.Max, backoff.DefaultMax)))
}

func (m *Manager) httpContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, m.http)
}

// fetch asks the token endpoint for new tokens, retrying transient failures.
func (m *Manager) fetch(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	var out *oauth2.Token
	err := m.retryLoop(ctx, func(ctx context.Context) error {
		t, err := m.oauth.TokenSource(m.httpContext(ctx), &oauth2.Token{RefreshToken: refreshToken}).Token()
		if err != nil {
			if m.needsReauth(err) {
				return backoff.Permanent(err)
			}
			return transient(err)
		}
		out = t
		return nil
	})
	return out, err
}

// transient marks err for [backoff.Retry]: network errors, 429 and server
// errors are worth another try, other responses are not.
func transient(err error) error {
	re, ok := errors.AsType[*oauth2.RetrieveError](err)
	if !ok || re.Response == nil {
		return err
	}
	code := re.Response.StatusCode
	if code != http.StatusTooManyRequests && code < http.StatusInternalServerError {
		return backoff.Permanent(err)
	}
	if d, ok := retryAfter(re.Response.Header.Get("Retry-After")); ok {
		return backoff.RetryAfter(err, d)
	}
	return err
}

// retryAfter reads the delay-seconds form of Retry-After; the date form
// falls back to the retry policy.
func retryAfter(v string) (time.Duration, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return 0, false
	}
	return time.Duration(min(n, 3600)) * time.Second, true
}

// providerError turns an error of golang.org/x/oauth2 into one that is safe
// to show: a response body may hold secrets.
func providerError(op string, err error) error {
	re, ok := errors.AsType[*oauth2.RetrieveError](err)
	if !ok {
		return fmt.Errorf("oauthclient: %s: %w", op, err)
	}
	status := 0
	if re.Response != nil {
		status = re.Response.StatusCode
	}
	return &TokenError{Op: op, StatusCode: status, Code: errorCode(re.ErrorCode)}
}

func bearer(rec Record, access string) *oauth2.Token {
	return &oauth2.Token{AccessToken: access, TokenType: rec.TokenType, Expiry: rec.ExpiresAt}
}

func (m *Manager) fresh(rec Record) bool {
	return rec.ExpiresAt.IsZero() || m.clock.Now().Add(m.leeway).Before(rec.ExpiresAt)
}

func (m *Manager) expired(rec Record) bool {
	return !rec.ExpiresAt.IsZero() && !m.clock.Now().Before(rec.ExpiresAt)
}

// The kinds of sealed values, part of their additional data.
const (
	kindAccess   = "access_token"
	kindRefresh  = "refresh_token"
	kindVerifier = "verifier"
)

func (m *Manager) seal(kind, owner, value string) ([]byte, error) {
	b, err := m.sealer.Seal(keyring.AAD("oauthclient", kind, m.provider, owner), []byte(value))
	if err != nil {
		return nil, fmt.Errorf("oauthclient: seal %s: %w", kind, err)
	}
	return b, nil
}

// open returns "" for an absent value.
func (m *Manager) open(kind, owner string, sealed []byte) (string, error) {
	if len(sealed) == 0 {
		return "", nil
	}
	b, err := m.sealer.Open(keyring.AAD("oauthclient", kind, m.provider, owner), sealed)
	if err != nil {
		return "", fmt.Errorf("oauthclient: open %s: %w", kind, err)
	}
	return string(b), nil
}

// lock takes the owner's lock, which serializes refreshing, connecting and
// disconnecting.
func (m *Manager) lock(ctx context.Context, owner string) (func(), error) {
	m.mu.Lock()
	l := m.locks[owner]
	if l == nil {
		l = &ownerLock{ch: make(chan struct{}, 1)}
		m.locks[owner] = l
	}
	l.refs++
	m.mu.Unlock()

	release := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if l.refs--; l.refs == 0 {
			delete(m.locks, owner)
		}
	}
	select {
	case l.ch <- struct{}{}:
		return func() { <-l.ch; release() }, nil
	case <-ctx.Done():
		release()
		return nil, fmt.Errorf("oauthclient: lock account: %w", ctx.Err())
	}
}

func (m *Manager) pending(owner string) (unsavedRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.unsaved[owner]
	return u, ok
}

func (m *Manager) forget(owner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.unsaved, owner)
}
