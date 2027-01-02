package oauth

import (
	"cmp"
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

	"github.com/aurimasniekis/go-x/auth/token"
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
//
// With [WithRefreshRepeat] a used refresh token is accepted again under the
// conditions described there, and answered with another pair
// ([EventRefreshRepeated]). Of the refresh tokens issued for one token only
// one can be exchanged; presenting a second one revokes the grant. Without a
// transaction, a repeat that fails after it was counted still counts towards
// [RefreshRepeatLimit].
//
// Confidential clients (static or registered for a secret) must
// authenticate; failures are throttled with exponential backoff per client
// and per address.
//
// Errors follow RFC 6749 section 5.2: invalid_request, invalid_client (401),
// invalid_grant, unsupported_grant_type, invalid_scope, invalid_target,
// temporarily_unavailable (429) and server_error (500). The messages never
// reveal which check of a code or token failed.
//
// With [WithTransactor] the exchange runs in one transaction, which also
// commits the revocation that follows a reused code or refresh token.
//
// That revocation is kept whatever happens around it. It is not canceled when
// ctx is. A failing [WithAuditTx] hook does not roll it back: it commits and
// the answer is server_error, with the hook's error in [Error.Unwrap]. If the
// transaction fails all the same, the grant is revoked in a second one, named
// "oauth.revoke_reused", and the event goes to [WithAudit].
func (s *Server[S]) Token(ctx context.Context, ip string, form url.Values, basic *ClientAuth) (*TokenResponse, *Error) {
	// The early lookup only serves to not open a transaction.
	r, e := s.prepareToken(ctx, ip, form, basic, s.cfg.transactor != nil)
	if e != nil {
		return nil, e
	}
	var res TokenResult
	var reused *Event
	err := s.atomically(ctx, "oauth.token", func(c change[S]) (err error) {
		c.reused = &reused
		res, err = c.token(ctx, r)
		return err
	})
	if err != nil {
		if reused != nil {
			err = s.revokeReused(ctx, *reused, err)
		}
		e := asError(err)
		s.emit(ctx, Event{Type: EventRejected, ClientID: r.clientID, IP: ip, Reason: string(e.Code)})
		return nil, e
	}
	if res.Refused != nil {
		return nil, res.Refused
	}
	return res.Response, nil
}

// TokenRequest is a token request that passed the checks of
// [Server.PrepareToken], for [Server.TokenTx]. It holds digests, not the
// code, token or client secret, is not changed by TokenTx and is safe for
// concurrent use.
//
// It carries the result of client authentication, which TokenTx does not
// repeat: a secret rotated or a client removed after PrepareToken is not
// noticed. Use it at once, only to answer the HTTP request it was prepared
// from (transaction retries included), and never store it. Codes, tokens and
// grants are checked again inside the transaction.
type TokenRequest struct {
	ip       string
	clientID string
	// unknown is authenticateClient's unknownClient.
	unknown   bool
	grantType string
	// digests are those the code or refresh token may be stored under.
	digests [][]byte
	// redirectURI and challenge are what a code must be bound to.
	redirectURI string
	challenge   string
	// scope is the optional scope of a refresh.
	scope string
}

// TokenResult is the outcome of [Server.TokenTx]. Exactly one of Response
// and Refused is set. Commit the transaction in both cases: a refusal may
// carry a revocation that must not be lost. This includes a server_error
// refusal, which means the [WithAuditTx] hook failed to record a reuse; its
// error is in [Error.Unwrap].
type TokenResult struct {
	// Response is the success response.
	Response *TokenResponse
	// Refused is the protocol error to answer with.
	Refused *Error
	// ClientID is the client of the request. UserID and GrantID are set
	// for a success; a refusal for a reused code sets GrantID and one for
	// a reused refresh token sets both.
	ClientID string
	UserID   string
	GrantID  string
}

// PrepareToken does the part of [Server.Token] that must stay outside a
// transaction: the rate limit, the form checks, client authentication with
// its backoff, and a lookup that refuses an unknown code or refresh token.
// Call it before opening the transaction and pass the request to
// [Server.TokenTx]; the arguments are those of Token. The error is the one to
// answer with.
//
// It must not be called inside a write transaction: the backoff store and the
// reads use their own connections.
func (s *Server[S]) PrepareToken(ctx context.Context, ip string, form url.Values, basic *ClientAuth) (*TokenRequest, *Error) {
	return s.prepareToken(ctx, ip, form, basic, true)
}

// TokenTx exchanges a prepared code or refresh token through q. It returns
// [ErrTxUnsupported] when the store does not implement [TxStore].
// [WithRefreshRepeat] applies as in [Server.Token]; an accepted repeat writes
// through q like a first use.
//
// A protocol refusal is not an error: it is [TokenResult.Refused], with a nil
// error, and the transaction must be committed. The revocation after a reused
// code or refresh token is made through q even if ctx is canceled and even if
// the [WithAuditTx] hook fails (see [TokenResult]); it is lost if q's
// transaction does not commit. An error means a failure
// (answer 500, server_error): roll back. It may be called again with the same
// request when the transaction is retried; that uses no rate limit and, as
// events wait for the commit, reports each event once. Send the response only
// after the commit.
func (s *Server[S]) TokenTx(ctx context.Context, q TxQuerier, r *TokenRequest) (TokenResult, error) {
	c, err := s.within(q)
	if err != nil {
		return TokenResult{}, err
	}
	if r == nil {
		return TokenResult{}, reasonError("oauth: token: nil request")
	}
	return c.token(ctx, r)
}

func (s *Server[S]) prepareToken(ctx context.Context, ip string, form url.Values, basic *ClientAuth, lookup bool) (*TokenRequest, *Error) {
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
	r := &TokenRequest{ip: ip, clientID: clientID, unknown: unknown, grantType: form.Get("grant_type")}
	switch r.grantType {
	case "authorization_code":
		e = s.prepareCode(ctx, r, form, lookup)
	case "refresh_token":
		e = s.prepareRefresh(ctx, r, form, lookup)
	case "":
		e = badRequest(CodeInvalidRequest, "grant_type is required")
	default:
		e = badRequest(CodeUnsupportedGrantType, "grant_type must be authorization_code or refresh_token")
	}
	if e != nil {
		s.emit(ctx, Event{Type: EventRejected, ClientID: clientID, IP: ip, Reason: string(e.Code)})
		return nil, e
	}
	return r, nil
}

func invalidCode() *Error {
	return badRequest(CodeInvalidGrant, "the authorization code is invalid, expired or already used")
}

func invalidRefresh() *Error {
	return badRequest(CodeInvalidGrant, "the refresh token is invalid, expired or already used")
}

func (s *Server[S]) prepareCode(ctx context.Context, r *TokenRequest, form url.Values, lookup bool) *Error {
	code, verifier, redirect := form.Get("code"), form.Get("code_verifier"), form.Get("redirect_uri")
	if code == "" || verifier == "" || redirect == "" {
		return badRequest(CodeInvalidRequest, "code, redirect_uri and code_verifier are required")
	}
	if !verifierRE.MatchString(verifier) {
		return badRequest(CodeInvalidRequest, "code_verifier is malformed")
	}
	if !s.resourceMatches(form["resource"]) {
		return badRequest(CodeInvalidTarget, "resource is not served by this server")
	}
	r.redirectURI, r.challenge = redirect, pkceChallenge(verifier)
	r.digests = s.lookupDigests(s.fmtCode, code)
	if r.digests == nil || r.unknown {
		return invalidCode()
	}
	if !lookup {
		return nil
	}
	_, err := find(r.digests, func(d []byte) (CodeRecord, error) { return s.st.Code(ctx, d) })
	if errors.Is(err, ErrNotFound) {
		return invalidCode()
	}
	if err != nil {
		return internalError("get code", err)
	}
	return nil
}

func (s *Server[S]) prepareRefresh(ctx context.Context, r *TokenRequest, form url.Values, lookup bool) *Error {
	raw := form.Get("refresh_token")
	if raw == "" {
		return badRequest(CodeInvalidRequest, "refresh_token is required")
	}
	if !s.resourceMatches(form["resource"]) {
		return badRequest(CodeInvalidTarget, "resource is not served by this server")
	}
	r.scope = form.Get("scope")
	r.digests = s.lookupDigests(s.fmtRefresh, raw)
	if r.digests == nil || r.unknown {
		return invalidRefresh()
	}
	if !lookup {
		return nil
	}
	rec, err := find(r.digests, func(d []byte) (TokenRecord, error) { return s.st.TokenByDigest(ctx, d) })
	if errors.Is(err, ErrNotFound) || (err == nil && rec.Kind != KindRefresh) {
		return invalidRefresh()
	}
	if err != nil {
		return internalError("get token", err)
	}
	return nil
}

// token is the part of the token endpoint that writes. A failure is returned
// as the error, a refusal in the result.
func (c change[S]) token(ctx context.Context, r *TokenRequest) (TokenResult, error) {
	res := TokenResult{ClientID: r.clientID}
	var e *Error
	if r.grantType == "authorization_code" {
		e = c.exchangeCode(ctx, r, &res)
	} else {
		e = c.refresh(ctx, r, &res)
	}
	if e == nil {
		return res, nil
	}
	// A server_error rolls back, except the one that reports an unaudited
	// reuse: its revocation must commit.
	if e.Code == CodeServerError && !errors.Is(e, errReuseAudit) {
		return TokenResult{}, e.cause
	}
	res.Response, res.Refused = nil, e
	c.notify(ctx, Event{Type: EventRejected, ClientID: r.clientID, IP: r.ip, Reason: string(e.Code)})
	return res, nil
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
// one with a secret, or a stored one whose record says so. Other clients are
// public: their requests are bound to them by the code or token they present,
// not by a secret.
//
// A secret sent for anything but a confidential client, an unknown ID
// included, is checked against a dummy under the same number of throttle
// steps, so that it costs what a wrong secret costs.
//
// A public ID the server issued (_cl_) is not looked up: its format says it
// has no secret. The other IDs that may be stored are: confidential ones the
// server issued (_cc_) and those [WithClientIDs] accepts. unknownClient is set
// for one of them that has no record and came without a secret. It is let
// through like a public client, but must not be given tokens: the record may
// have been that of a confidential client, deleted while codes or refresh
// tokens of it live on.
func (s *Server[S]) authenticateClient(ctx context.Context, ip string, form url.Values, basic *ClientAuth) (clientID string, unknownClient bool, e *Error) {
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
	// throttled is the client the failures count against; "" for none.
	throttled := id
	var check func() (bool, error)
	sc, isStatic := s.static[id]
	switch {
	case isStatic && sc.secret:
		check = func() (bool, error) {
			got := sha256.Sum256([]byte(secret))
			return subtle.ConstantTimeCompare(got[:], sc.digest[:]) == 1, nil
		}
	case isStatic && secret == "":
		return id, false, nil
	default:
		// Look the client up before the throttle: only a client that
		// exists gets its own backoff state, or anyone could fill the
		// backoff store with made-up IDs.
		lookup := s.fmtClient.Check(id) != nil && s.stored(id)
		var c Client
		found := false
		if lookup {
			var err error
			c, err = s.st.Client(ctx, id)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return "", false, internalError("get client", err)
			}
			found = err == nil
		}
		switch {
		case found && !isStatic && s.needsSecret(id, c):
			check = func() (bool, error) { return s.checkRegisteredSecret(c, secret), nil }
		case secret != "":
			throttled = ""
			check = func() (bool, error) {
				s.checkRegisteredSecret(dummyClient(), secret)
				return false, nil
			}
		default:
			return id, lookup && !found, nil
		}
	}
	if e := s.throttle(ctx, ip, throttled, check); e != nil {
		return "", false, e
	}
	return id, false, nil
}

// dummyClient stands in for a client that has no secret to compare with.
func dummyClient() Client {
	return Client{SecretDigest: make([]byte, sha256.Size)}
}

func invalidClient() *Error {
	return newError(CodeInvalidClient, 401, "client authentication failed")
}

// pkceChallenge returns the S256 challenge of a verifier.
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (c change[S]) exchangeCode(ctx context.Context, r *TokenRequest, res *TokenResult) *Error {
	s := c.s
	// Check the bindings with a read that does not consume the code: a
	// party that merely saw the code (logs, referrer) but lacks the
	// verifier or the client must not be able to spend it, nor make the
	// legitimate exchange look like a replay.
	peek, err := find(r.digests, func(d []byte) (CodeRecord, error) { return c.st.Code(ctx, d) })
	if errors.Is(err, ErrNotFound) {
		return invalidCode()
	}
	if err != nil {
		return internalError("get code", err)
	}
	if peek.ClientID != r.clientID || peek.RedirectURI != r.redirectURI ||
		subtle.ConstantTimeCompare([]byte(r.challenge), []byte(peek.CodeChallenge)) != 1 {
		return invalidCode()
	}
	now := s.now()
	// A code that expired unused is only late: refuse it without taking it,
	// so that a retry is not seen as a replay. A used one goes on to the
	// reuse handling however old it is (RFC 6749 section 4.1.2).
	if peek.UsedAt.IsZero() && !now.Before(peek.ExpiresAt) {
		return invalidCode()
	}
	rec, err := find(r.digests, func(d []byte) (CodeRecord, error) { return c.st.TakeCode(ctx, d, now) })
	if errors.Is(err, ErrNotFound) {
		return invalidCode()
	}
	if err != nil {
		return internalError("take code", err)
	}
	if !rec.UsedAt.IsZero() {
		// A replayed code: whoever holds the grant's tokens may be the
		// attacker, so end the grant.
		res.GrantID = rec.GrantID
		if e := c.endReused(ctx, Event{Type: EventReuseDetected, ClientID: rec.ClientID, GrantID: rec.GrantID, IP: r.ip, Reason: "code"}); e != nil {
			return e
		}
		return invalidCode()
	}
	if !now.Before(rec.ExpiresAt) {
		return invalidCode()
	}
	g, err := c.st.Grant(ctx, rec.GrantID)
	if errors.Is(err, ErrNotFound) || (err == nil && (!g.Active(now) || g.Resource != s.resource)) {
		return invalidCode()
	}
	if err != nil {
		return internalError("get grant", err)
	}
	resp, e := c.issue(ctx, g, "", "", time.Time{})
	if e != nil {
		return e
	}
	if err := c.touch(ctx, g.ID); err != nil {
		return internalError("touch grant", err)
	}
	if err := c.changed(ctx, Event{Type: EventTokenIssued, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: r.ip}); err != nil {
		return internalError("issue tokens", err)
	}
	res.Response, res.UserID, res.GrantID = resp, g.UserID, g.ID
	return nil
}

func (c change[S]) refresh(ctx context.Context, r *TokenRequest, res *TokenResult) *Error {
	s := c.s
	rec, err := find(r.digests, func(d []byte) (TokenRecord, error) { return c.st.TokenByDigest(ctx, d) })
	if errors.Is(err, ErrNotFound) || (err == nil && rec.Kind != KindRefresh) {
		return invalidRefresh()
	}
	if err != nil {
		return internalError("get token", err)
	}
	now := s.now()
	g, err := c.st.Grant(ctx, rec.GrantID)
	if errors.Is(err, ErrNotFound) {
		return invalidRefresh()
	}
	if err != nil {
		return internalError("get grant", err)
	}
	if g.ClientID != r.clientID || !now.Before(rec.ExpiresAt) || !g.Active(now) || g.Resource != s.resource {
		return invalidRefresh()
	}
	if g.NoRefresh {
		return badRequest(CodeUnauthorizedClient, "the client did not register the refresh_token grant")
	}
	narrow, se := s.refreshScope(r.scope, g.Scopes)
	if se != nil {
		return se
	}
	// reused ends the grant: the legitimate client and a thief may both hold
	// tokens of it.
	reused := func(reason string, age time.Duration) *Error {
		res.UserID, res.GrantID = g.UserID, g.ID
		if e := c.endReused(ctx, Event{Type: EventReuseDetected, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: r.ip, Reason: reason, Age: age}); e != nil {
			return e
		}
		return invalidRefresh()
	}
	// The parent is written before the token itself, everywhere, so that
	// transactions cannot deadlock.
	adopted, e := c.adopt(ctx, rec, now)
	if e != nil {
		return e
	}
	if !adopted {
		return reused(reasonRepeated, 0)
	}
	first := rec.UsedAt.IsZero()
	if first {
		first, e = c.rotate(ctx, rec.ID, now)
		if e != nil {
			return e
		}
	}
	// With WithRefreshRepeat the new tokens name the one they replace, and
	// the refresh TTL counts from its first use, for a repeat too.
	var parent string
	var from time.Time
	ev := Event{Type: EventTokenRefreshed, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: r.ip}
	if c.s.cfg.refreshRepeat > 0 {
		parent, from = rec.ID, now
	}
	if !first {
		cur, outcome, e := c.repeat(ctx, r.digests, rec, now)
		if e != nil {
			return e
		}
		var age time.Duration
		if !cur.UsedAt.IsZero() {
			age = max(now.Sub(cur.UsedAt), 0)
		}
		switch outcome {
		case repeatReused:
			return reused("refresh", age)
		case repeatOverLimit:
			return invalidRefresh()
		case repeatAccepted:
			from, ev.Type, ev.Age = cur.UsedAt, EventRefreshRepeated, age
		}
	}
	resp, e := c.issue(ctx, g, narrow, parent, from)
	if e != nil {
		return e
	}
	if err := c.touch(ctx, g.ID); err != nil {
		return internalError("touch grant", err)
	}
	if err := c.changed(ctx, ev); err != nil {
		return internalError("refresh tokens", err)
	}
	res.Response, res.UserID, res.GrantID = resp, g.UserID, g.ID
	return nil
}

// revokeTimeout bounds the writes that do not end with the request's context:
// the revocation of a reused code or refresh token and of the late grants of a
// deleted client, and the record of an access token's first use.
const revokeTimeout = 5 * time.Second

// errReuseAudit marks the error of the [WithAuditTx] hook on a reuse event.
var errReuseAudit = reasonError("oauth: the reuse was not audited")

// endReused ends the grant of a replayed code or refresh token, named by the
// reuse event e. Neither a client that hangs up nor a failing audit hook may
// undo that: the context is detached, and the hook's error is returned as a
// server_error that does not roll back.
func (c change[S]) endReused(ctx context.Context, e Event) *Error {
	if c.reused != nil {
		*c.reused = &e
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	if _, err := c.revokeOne(ctx, e.GrantID, reuseReason(e)); err != nil && !errors.Is(err, ErrNotFound) {
		return internalError("revoke grant", err)
	}
	if err := c.changed(ctx, e); err != nil {
		return internalError("reuse", errors.Join(errReuseAudit, err))
	}
	return nil
}

// revokeReused revokes the grant of the reuse event e again, after the
// transaction that did so failed with cause, and returns the error to report.
// The event goes to [WithAudit], since no transaction recorded it.
func (s *Server[S]) revokeReused(ctx context.Context, e Event, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	err := s.atomically(ctx, "oauth.revoke_reused", func(c change[S]) error {
		_, err := c.revokeOne(ctx, e.GrantID, reuseReason(e))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	})
	if err != nil {
		return errors.Join(cause, wrapOp("revoke reused grant", err))
	}
	s.emit(ctx, e)
	return cause
}

// reuseReason is the RevokeReason for the reuse event e.
func reuseReason(e Event) string {
	if e.Reason == "code" {
		return RevokedCodeReuse
	}
	return RevokedTokenReuse
}

// refreshScope checks the optional scope of a refresh request, which may name
// any of the grant's scopes, and returns the narrowed scope of the access
// token, or "" for all of them. Narrowing needs a [GrantStore], which keeps
// the token's scope.
func (s *Server[S]) refreshScope(raw string, granted []string) (string, *Error) {
	want := strings.Fields(raw)
	if s.cfg.ignoreUnknown {
		want = slices.DeleteFunc(want, func(w string) bool {
			_, known := s.scopeNames[w]
			return !known && !slices.Contains(granted, w)
		})
	}
	// Nothing named, or nothing left, is as if no scope was sent.
	if len(want) == 0 {
		return "", nil
	}
	for _, w := range want {
		if !slices.Contains(granted, w) {
			return "", badRequest(CodeInvalidScope, "scope exceeds the grant")
		}
	}
	narrowed := slices.DeleteFunc(slices.Clone(granted), func(g string) bool { return !slices.Contains(want, g) })
	if len(narrowed) == len(granted) {
		return "", nil
	}
	if _, ok := s.st.(GrantStore[S]); !ok {
		return "", badRequest(CodeInvalidScope, "narrowing the scope of a refresh is not supported")
	}
	return strings.Join(narrowed, " "), nil
}

// issue creates and stores an access token and a refresh token for g. A
// non-empty narrow is the scope of the access token; the refresh token keeps
// the whole grant (RFC 6749 section 6). parent is the ID of the refresh token
// both replace, or "". The refresh TTL counts from refreshFrom, or from now
// when it is zero.
func (c change[S]) issue(ctx context.Context, g Grant[S], narrow, parent string, refreshFrom time.Time) (*TokenResponse, *Error) {
	s := c.s
	now := s.now()
	if refreshFrom.IsZero() {
		refreshFrom = now
	}
	capped := func(from time.Time, d time.Duration) time.Time {
		t := from.Add(d)
		if !g.ExpiresAt.IsZero() && t.After(g.ExpiresAt) {
			return g.ExpiresAt
		}
		return t
	}
	access, accessDigest, err := s.newSecret(s.fmtAccess)
	if err != nil {
		return nil, internalError("access token", err)
	}
	aid, err := generateID(s.cfg.newTokenID)
	if err != nil {
		return nil, internalError("token id", err)
	}
	at := TokenRecord{ID: aid, Kind: KindAccess, GrantID: g.ID, CreatedAt: now, ExpiresAt: capped(now, s.cfg.ttls.Access), Scope: narrow, ParentID: parent}
	if err := c.st.PutToken(ctx, accessDigest, at); err != nil {
		return nil, internalError("put token", err)
	}
	resp := &TokenResponse{
		AccessToken: access, TokenType: "Bearer", ExpiresIn: int64(at.ExpiresAt.Sub(now) / time.Second),
		Scope: cmp.Or(narrow, strings.Join(g.Scopes, " ")),
	}
	if g.NoRefresh {
		return resp, nil
	}
	refresh, refreshDigest, err := s.newSecret(s.fmtRefresh)
	if err != nil {
		return nil, internalError("refresh token", err)
	}
	rid, err := generateID(s.cfg.newTokenID)
	if err != nil {
		return nil, internalError("token id", err)
	}
	rt := TokenRecord{ID: rid, Kind: KindRefresh, GrantID: g.ID, CreatedAt: now, ExpiresAt: capped(refreshFrom, s.cfg.ttls.Refresh), ParentID: parent}
	if err := c.st.PutToken(ctx, refreshDigest, rt); err != nil {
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
// ip are as in [Server.Token]. With [WithTransactor] the revocation runs in
// one transaction, opened only when the token is one of the client's.
func (s *Server[S]) Revoke(ctx context.Context, ip string, form url.Values, basic *ClientAuth) *Error {
	r, e := s.prepareRevoke(ctx, ip, form, basic, s.cfg.transactor != nil)
	if e != nil {
		return e
	}
	if r.digests == nil {
		return nil
	}
	err := s.atomically(ctx, "oauth.revoke", func(c change[S]) error {
		_, err := c.revoke(ctx, r)
		return err
	})
	if err != nil {
		return asError(err)
	}
	return nil
}

// RevokeRequest is a revocation request that passed the checks of
// [Server.PrepareRevoke], for [Server.RevokeTx]. It holds digests, not the
// token or client secret, is not changed by RevokeTx and is safe for
// concurrent use.
type RevokeRequest struct {
	ip       string
	clientID string
	// digests are those the token may be stored under; nil when there is
	// nothing to revoke.
	digests [][]byte
}

// RevokeResult is the outcome of [Server.RevokeTx].
type RevokeResult struct {
	// Revoked is true when this request revoked the grant: it is false for
	// an unknown or foreign token and for an already revoked grant. Answer
	// 200 either way (RFC 7009).
	Revoked bool
	// ClientID is the client of the request. UserID and GrantID are set
	// when Revoked is true.
	ClientID string
	UserID   string
	GrantID  string
}

// PrepareRevoke does the part of [Server.Revoke] that must stay outside a
// transaction: the rate limit, the form checks, client authentication with
// its backoff, and a lookup of the token, so that RevokeTx has nothing to do
// for an unknown or foreign one. The arguments are those of Revoke; the error
// is the one to answer with. It must not be called inside a write
// transaction.
func (s *Server[S]) PrepareRevoke(ctx context.Context, ip string, form url.Values, basic *ClientAuth) (*RevokeRequest, *Error) {
	return s.prepareRevoke(ctx, ip, form, basic, true)
}

// RevokeTx revokes the grant of a prepared token through q. It returns
// [ErrTxUnsupported] when the store does not implement [TxStore]; on an
// error roll the transaction back and answer 500. It may be called again with
// the same request when the transaction is retried.
func (s *Server[S]) RevokeTx(ctx context.Context, q TxQuerier, r *RevokeRequest) (RevokeResult, error) {
	c, err := s.within(q)
	if err != nil {
		return RevokeResult{}, err
	}
	if r == nil {
		return RevokeResult{}, reasonError("oauth: revoke: nil request")
	}
	res, err := c.revoke(ctx, r)
	if err != nil {
		if e, ok := errors.AsType[*Error](err); ok {
			return RevokeResult{}, e.cause
		}
		return RevokeResult{}, err
	}
	return res, nil
}

func (s *Server[S]) prepareRevoke(ctx context.Context, ip string, form url.Values, basic *ClientAuth, lookup bool) (*RevokeRequest, *Error) {
	if e := s.allow(s.cfg.limits.Revoke, ip); e != nil {
		return nil, e
	}
	if e := onceOnly(form, "token", "client_id", "client_secret", "token_type_hint"); e != nil {
		return nil, e
	}
	clientID, _, e := s.authenticateClient(ctx, ip, form, basic)
	if e != nil {
		return nil, e
	}
	raw := form.Get("token")
	if raw == "" {
		return nil, badRequest(CodeInvalidRequest, "token is required")
	}
	r := &RevokeRequest{ip: ip, clientID: clientID}
	for _, f := range [...]token.Format{s.fmtAccess, s.fmtRefresh} {
		if r.digests = s.lookupDigests(f, raw); r.digests != nil {
			break
		}
	}
	if r.digests == nil || !lookup {
		return r, nil
	}
	_, ok, e := s.direct().revocable(ctx, r)
	if e != nil {
		return nil, e
	}
	if !ok {
		r.digests = nil
	}
	return r, nil
}

// revocable returns the grant of the request's token, and false when the
// token is unknown or was issued to another client.
func (c change[S]) revocable(ctx context.Context, r *RevokeRequest) (Grant[S], bool, *Error) {
	var none Grant[S]
	rec, err := find(r.digests, func(d []byte) (TokenRecord, error) { return c.st.TokenByDigest(ctx, d) })
	if errors.Is(err, ErrNotFound) {
		return none, false, nil
	}
	if err != nil {
		return none, false, internalError("get token", err)
	}
	g, err := c.st.Grant(ctx, rec.GrantID)
	if errors.Is(err, ErrNotFound) || (err == nil && g.ClientID != r.clientID) {
		return none, false, nil
	}
	if err != nil {
		return none, false, internalError("get grant", err)
	}
	return g, true, nil
}

// revoke is the part of the revocation endpoint that writes. Its errors are
// *Error.
func (c change[S]) revoke(ctx context.Context, r *RevokeRequest) (RevokeResult, error) {
	res := RevokeResult{ClientID: r.clientID}
	if r.digests == nil {
		return res, nil
	}
	g, ok, e := c.revocable(ctx, r)
	if e != nil {
		return RevokeResult{}, e
	}
	if !ok {
		return res, nil
	}
	revoked, err := c.revokeOne(ctx, g.ID, RevokedByClient)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return RevokeResult{}, internalError("revoke grant", err)
	}
	if !revoked || !g.RevokedAt.IsZero() {
		return res, nil
	}
	if err := c.changed(ctx, Event{Type: EventRevoked, ClientID: g.ClientID, UserID: g.UserID, GrantID: g.ID, IP: r.ip, Reason: RevokedByClient}); err != nil {
		return RevokeResult{}, internalError("revoke", err)
	}
	res.Revoked, res.UserID, res.GrantID = true, g.UserID, g.ID
	return res, nil
}

// Authenticate checks a bearer access token and returns the grant it
// belongs to. The application then enforces the grant's scopes and payload.
// For a token narrowed at refresh, [Grant.Scopes] are the token's, but
// [Grant.Scope], the application's payload, is still the whole grant's. An
// application that uses narrowing should authorize from Scopes, not from the
// payload.
//
// Every refusal (malformed, unknown, a refresh token, expired, revoked
// grant, a grant for another resource) returns exactly [ErrInvalidToken]. A
// store failure is returned wrapped and not as ErrInvalidToken, so that an
// outage is answered with a server error and not a 401.
//
// With [WithRefreshRepeat] the first accepted use of an access token that
// came from a refresh also writes that down: from then on the replaced refresh
// token is accepted again only within [RefreshRepeatOverlap] of its rotation.
// The call that writes does so before it returns; a parallel call with the
// same token may return first. The write is not canceled when ctx is, and is
// given five seconds. A failed write does not fail the call; it goes to
// [WithErrorHook] and a later call tries again. Do not call
// Authenticate inside a write transaction of a database with one writer.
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
	if rec.Scope != "" {
		want := strings.Fields(rec.Scope)
		g.Scopes = slices.DeleteFunc(slices.Clone(g.Scopes), func(name string) bool { return !slices.Contains(want, name) })
		// A grant without scopes might read as full access.
		if len(g.Scopes) == 0 {
			return nil, ErrInvalidToken
		}
	}
	if s.cfg.refreshRepeat > 0 && rec.ParentID != "" && rec.UsedAt.IsZero() {
		s.markReplacementUsed(ctx, rec, now)
	}
	s.recordUse(ctx, &g, now)
	return &g, nil
}
