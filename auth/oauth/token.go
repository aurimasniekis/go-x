package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// verifierRE matches a PKCE code verifier (RFC 7636 section 4.1).
var verifierRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

// ClientAuth carries client credentials sent in an HTTP Basic header
// (client_secret_basic), already decoded.
type ClientAuth struct {
	ID     string
	Secret string
}

// TokenResponse is a successful token endpoint response (RFC 6749 section 5.1).
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// Token handles a token endpoint request: grant_type authorization_code
// (with code, redirect_uri, code_verifier) or refresh_token. form holds the
// parsed request body; basic is the decoded Basic header, or nil. ip is the
// client address.
//
// Authorization codes are single use and short lived and are bound to the
// client, the redirect URI and the PKCE verifier. A code presented twice
// revokes the grant it created. Each refresh token can be used once: it is
// replaced by a new one, and presenting a used one revokes the whole grant.
// Confidential clients (static or registered for a secret) must
// authenticate; failures are throttled with exponential backoff per client
// and per address.
//
// Errors follow RFC 6749 section 5.2: invalid_request, invalid_client (401),
// invalid_grant, unsupported_grant_type, invalid_scope, invalid_target,
// temporarily_unavailable (429) and server_error (500). The messages never
// reveal which check of a code or token failed.
func (s *Server[S]) Token(ctx context.Context, ip string, form url.Values, basic *ClientAuth) (*TokenResponse, *Error) {
	if e := s.allow(s.cfg.limits.Token, ip); e != nil {
		return nil, e
	}
	if e := onceOnly(form, "grant_type", "code", "redirect_uri", "code_verifier", "refresh_token", "client_id", "client_secret", "scope", "resource"); e != nil {
		return nil, e
	}
	clientID, unknown, e := s.authenticateClient(ctx, ip, form, basic)
	if e != nil {
		s.emit(ctx, Event{Type: EventRejected, IP: ip, Reason: string(e.Code)})
		return nil, e
	}
	var resp *TokenResponse
	switch gt := form.Get("grant_type"); gt {
	case "authorization_code":
		resp, e = s.exchangeCode(ctx, ip, clientID, unknown, form)
	case "refresh_token":
		resp, e = s.refresh(ctx, ip, clientID, unknown, form)
	case "":
		e = badRequest(CodeInvalidRequest, "grant_type is required")
	default:
		e = badRequest(CodeUnsupportedGrantType, "grant_type must be authorization_code or refresh_token")
	}
	if e != nil {
		s.emit(ctx, Event{Type: EventRejected, ClientID: clientID, IP: ip, Reason: string(e.Code)})
		return nil, e
	}
	return resp, nil
}

// onceOnly refuses a form that repeats a parameter (RFC 6749 section 3.2).
func onceOnly(form url.Values, keys ...string) *Error {
	for _, k := range keys {
		if len(form[k]) > 1 {
			return badRequest(CodeInvalidRequest, "parameter "+k+" must not be repeated")
		}
	}
	return nil
}

func clientKey(id string) string { return "oauth-client:" + id }

// authenticateClient establishes the client ID of a token or revocation
// request, and authenticates it when it is a confidential client: a static
// one with a secret, or one registered for a secret. Other clients are
// public: their requests are bound to them by the code or token they present,
// not by a secret.
//
// unknownConfidential is set for an ID with the form of a confidential client
// that has no record and came without a secret. It is let through like any
// unknown ID, but must not be given tokens: the record may have been deleted
// while codes or refresh tokens of the client live on.
func (s *Server[S]) authenticateClient(ctx context.Context, ip string, form url.Values, basic *ClientAuth) (clientID string, unknownConfidential bool, e *Error) {
	id, secret := form.Get("client_id"), form.Get("client_secret")
	if basic != nil {
		if secret != "" {
			return "", false, badRequest(CodeInvalidRequest, "use one client authentication method")
		}
		if id != "" && id != basic.ID {
			return "", false, badRequest(CodeInvalidRequest, "client_id does not match the Authorization header")
		}
		id, secret = basic.ID, basic.Secret
	}
	if id == "" {
		return "", false, badRequest(CodeInvalidRequest, "client_id is required")
	}
	if len(id) > maxClientIDURLLen {
		return "", false, invalidClient()
	}
	var check func() (bool, error)
	switch sc, isStatic := s.static[id]; {
	case isStatic && sc.secret:
		check = func() (bool, error) {
			got := sha256.Sum256([]byte(secret))
			return subtle.ConstantTimeCompare(got[:], sc.digest[:]) == 1, nil
		}
	case !isStatic && s.fmtConfidential.Check(id) == nil:
		// Look the client up before the throttle: only a client that
		// exists gets backoff state, or anyone could fill the backoff store
		// with made-up IDs.
		c, err := s.st.Client(ctx, id)
		if errors.Is(err, ErrNotFound) {
			if secret != "" {
				return "", false, invalidClient()
			}
			return id, true, nil
		}
		if err != nil {
			return "", false, internalError("get client", err)
		}
		// The ID format says a secret is required, so that an incomplete
		// record never turns the client into a public one.
		check = func() (bool, error) { return s.checkRegisteredSecret(c, secret), nil }
	default:
		if secret != "" {
			return "", false, invalidClient()
		}
		return id, false, nil
	}
	if e := s.throttle(ctx, ip, id, check); e != nil {
		return "", false, e
	}
	return id, false, nil
}

func invalidClient() *Error {
	return newError(CodeInvalidClient, 401, "client authentication failed")
}

// pkceChallenge returns the S256 challenge of a verifier.
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Server[S]) exchangeCode(ctx context.Context, ip, clientID string, unknown bool, form url.Values) (*TokenResponse, *Error) {
	code, verifier, redirect := form.Get("code"), form.Get("code_verifier"), form.Get("redirect_uri")
	if code == "" || verifier == "" || redirect == "" {
		return nil, badRequest(CodeInvalidRequest, "code, redirect_uri and code_verifier are required")
	}
	if !verifierRE.MatchString(verifier) {
		return nil, badRequest(CodeInvalidRequest, "code_verifier is malformed")
	}
	if !s.resourceMatches(form["resource"]) {
		return nil, badRequest(CodeInvalidTarget, "resource is not served by this server")
	}
	invalid := badRequest(CodeInvalidGrant, "the authorization code is invalid, expired or already used")
	digests := s.lookupDigests(s.fmtCode, code)
	if digests == nil || unknown {
		return nil, invalid
	}
	// Check the bindings with a read that does not consume the code: a
	// party that merely saw the code (logs, referrer) but lacks the
	// verifier or the client must not be able to spend it, nor make the
	// legitimate exchange look like a replay.
	peek, err := find(digests, func(d []byte) (CodeRecord, error) { return s.st.Code(ctx, d) })
	if errors.Is(err, ErrNotFound) {
		return nil, invalid
	}
	if err != nil {
		return nil, internalError("get code", err)
	}
	if peek.ClientID != clientID || peek.RedirectURI != redirect ||
		subtle.ConstantTimeCompare([]byte(pkceChallenge(verifier)), []byte(peek.CodeChallenge)) != 1 {
		return nil, invalid
	}
	now := s.now()
	rec, err := find(digests, func(d []byte) (CodeRecord, error) { return s.st.TakeCode(ctx, d, now) })
	if errors.Is(err, ErrNotFound) {
		return nil, invalid
	}
	if err != nil {
		return nil, internalError("take code", err)
	}
	if !rec.UsedAt.IsZero() {
		// A replayed code: whoever holds the grant's tokens may be the
		// attacker, so end the grant.
		if err := s.st.RevokeGrant(ctx, rec.GrantID, now); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, internalError("revoke grant", err)
		}
		s.emit(ctx, Event{Type: EventReuseDetected, ClientID: rec.ClientID, GrantID: rec.GrantID, IP: ip, Reason: "code"})
		return nil, invalid
	}
	if !now.Before(rec.ExpiresAt) {
		return nil, invalid
	}
	g, err := s.st.Grant(ctx, rec.GrantID)
	if errors.Is(err, ErrNotFound) || (err == nil && (!g.Active(now) || g.Resource != s.resource)) {
		return nil, invalid
	}
	if err != nil {
		return nil, internalError("get grant", err)
	}
	resp, e := s.issue(ctx, g)
	if e != nil {
		return nil, e
	}
	s.emit(ctx, Event{Type: EventTokenIssued, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: ip})
	return resp, nil
}

func (s *Server[S]) refresh(ctx context.Context, ip, clientID string, unknown bool, form url.Values) (*TokenResponse, *Error) {
	raw := form.Get("refresh_token")
	if raw == "" {
		return nil, badRequest(CodeInvalidRequest, "refresh_token is required")
	}
	if !s.resourceMatches(form["resource"]) {
		return nil, badRequest(CodeInvalidTarget, "resource is not served by this server")
	}
	invalid := badRequest(CodeInvalidGrant, "the refresh token is invalid, expired or already used")
	digests := s.lookupDigests(s.fmtRefresh, raw)
	if digests == nil || unknown {
		return nil, invalid
	}
	rec, err := find(digests, func(d []byte) (TokenRecord, error) { return s.st.TokenByDigest(ctx, d) })
	if errors.Is(err, ErrNotFound) || (err == nil && rec.Kind != KindRefresh) {
		return nil, invalid
	}
	if err != nil {
		return nil, internalError("get token", err)
	}
	now := s.now()
	g, err := s.st.Grant(ctx, rec.GrantID)
	if errors.Is(err, ErrNotFound) {
		return nil, invalid
	}
	if err != nil {
		return nil, internalError("get grant", err)
	}
	if g.ClientID != clientID || !now.Before(rec.ExpiresAt) || !g.Active(now) || g.Resource != s.resource {
		return nil, invalid
	}
	if g.NoRefresh {
		return nil, badRequest(CodeUnauthorizedClient, "the client did not register the refresh_token grant")
	}
	if se := checkRefreshScope(form.Get("scope"), g.Scopes); se != nil {
		return nil, se
	}
	first := rec.UsedAt.IsZero()
	if first {
		first, err = s.st.MarkRefreshUsed(ctx, rec.ID, now)
		if err != nil {
			return nil, internalError("mark refresh used", err)
		}
	}
	if !first {
		// Reuse of a rotated refresh token: the legitimate client and a
		// thief both hold tokens of this grant. End it.
		if err := s.st.RevokeGrant(ctx, g.ID, now); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, internalError("revoke grant", err)
		}
		s.emit(ctx, Event{Type: EventReuseDetected, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: ip, Reason: "refresh"})
		return nil, invalid
	}
	resp, e := s.issue(ctx, g)
	if e != nil {
		return nil, e
	}
	s.emit(ctx, Event{Type: EventTokenRefreshed, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: ip})
	return resp, nil
}

// parseRefreshScope checks the optional scope of a refresh request: it must
// name exactly the grant's scopes, since tokens cannot be narrowed.
func checkRefreshScope(raw string, granted []string) *Error {
	if raw == "" {
		return nil
	}
	want := strings.Fields(raw)
	for _, w := range want {
		if !slices.Contains(granted, w) {
			return badRequest(CodeInvalidScope, "scope exceeds the grant")
		}
	}
	for _, g := range granted {
		if !slices.Contains(want, g) {
			return badRequest(CodeInvalidScope, "narrowing the scope of a refresh is not supported")
		}
	}
	return nil
}

// issue creates and stores an access token and a refresh token for g.
func (s *Server[S]) issue(ctx context.Context, g Grant[S]) (*TokenResponse, *Error) {
	now := s.now()
	capped := func(d time.Duration) time.Time {
		t := now.Add(d)
		if t.After(g.ExpiresAt) {
			return g.ExpiresAt
		}
		return t
	}
	access, accessDigest, err := s.newSecret(s.fmtAccess)
	if err != nil {
		return nil, internalError("access token", err)
	}
	aid, err := newID()
	if err != nil {
		return nil, internalError("token id", err)
	}
	at := TokenRecord{ID: aid, Kind: KindAccess, GrantID: g.ID, CreatedAt: now, ExpiresAt: capped(s.cfg.ttls.Access)}
	if err := s.st.PutToken(ctx, accessDigest, at); err != nil {
		return nil, internalError("put token", err)
	}
	resp := &TokenResponse{
		AccessToken: access, TokenType: "Bearer", ExpiresIn: int64(at.ExpiresAt.Sub(now) / time.Second),
		Scope: strings.Join(g.Scopes, " "),
	}
	if g.NoRefresh {
		return resp, nil
	}
	refresh, refreshDigest, err := s.newSecret(s.fmtRefresh)
	if err != nil {
		return nil, internalError("refresh token", err)
	}
	rid, err := newID()
	if err != nil {
		return nil, internalError("token id", err)
	}
	rt := TokenRecord{ID: rid, Kind: KindRefresh, GrantID: g.ID, CreatedAt: now, ExpiresAt: capped(s.cfg.ttls.Refresh)}
	if err := s.st.PutToken(ctx, refreshDigest, rt); err != nil {
		return nil, internalError("put token", err)
	}
	resp.RefreshToken = refresh
	return resp, nil
}

// Revoke handles a revocation request (RFC 7009): it revokes the grant that
// the given token (access or refresh) belongs to, with all its tokens, when
// the token was issued to the authenticated client. Unknown, expired and
// foreign tokens are accepted silently, so a nil result does not say whether
// anything was revoked. form holds token (required) and client_id; basic and
// ip are as in [Server.Token].
func (s *Server[S]) Revoke(ctx context.Context, ip string, form url.Values, basic *ClientAuth) *Error {
	if e := s.allow(s.cfg.limits.Revoke, ip); e != nil {
		return e
	}
	if e := onceOnly(form, "token", "client_id", "client_secret", "token_type_hint"); e != nil {
		return e
	}
	clientID, _, e := s.authenticateClient(ctx, ip, form, basic)
	if e != nil {
		return e
	}
	raw := form.Get("token")
	if raw == "" {
		return badRequest(CodeInvalidRequest, "token is required")
	}
	for _, f := range [...]struct {
		kind TokenKind
		fn   func(string) [][]byte
	}{
		{KindAccess, func(r string) [][]byte { return s.lookupDigests(s.fmtAccess, r) }},
		{KindRefresh, func(r string) [][]byte { return s.lookupDigests(s.fmtRefresh, r) }},
	} {
		digests := f.fn(raw)
		if digests == nil {
			continue
		}
		rec, err := find(digests, func(d []byte) (TokenRecord, error) { return s.st.TokenByDigest(ctx, d) })
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return internalError("get token", err)
		}
		g, err := s.st.Grant(ctx, rec.GrantID)
		if errors.Is(err, ErrNotFound) || (err == nil && g.ClientID != clientID) {
			return nil
		}
		if err != nil {
			return internalError("get grant", err)
		}
		if err := s.st.RevokeGrant(ctx, g.ID, s.now()); err != nil && !errors.Is(err, ErrNotFound) {
			return internalError("revoke grant", err)
		}
		s.emit(ctx, Event{Type: EventRevoked, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: ip, Reason: "client"})
		return nil
	}
	return nil
}

// Authenticate checks a bearer access token and returns the grant it
// belongs to. The application then enforces the grant's scopes and payload.
//
// Every refusal (malformed, unknown, a refresh token, expired, revoked
// grant, a grant for another resource) returns exactly [ErrInvalidToken]. A
// store failure is returned wrapped and not as ErrInvalidToken, so that an
// outage is answered with a server error and not a 401.
func (s *Server[S]) Authenticate(ctx context.Context, raw string) (*Grant[S], error) {
	digests := s.lookupDigests(s.fmtAccess, raw)
	if digests == nil {
		return nil, ErrInvalidToken
	}
	rec, err := find(digests, func(d []byte) (TokenRecord, error) { return s.st.TokenByDigest(ctx, d) })
	if errors.Is(err, ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: authenticate: %w", err)
	}
	now := s.now()
	if rec.Kind != KindAccess || !now.Before(rec.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	g, err := s.st.Grant(ctx, rec.GrantID)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: authenticate: %w", err)
	}
	if !g.Active(now) || g.Resource != s.resource {
		return nil, ErrInvalidToken
	}
	return &g, nil
}
