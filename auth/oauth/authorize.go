package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// maxStateLen bounds the opaque state a client sends.
const maxStateLen = 2048

// challengeRE matches the base64url form of a SHA-256 digest (RFC 7636).
var challengeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// AuthorizeParams are the parameters of an authorization request (RFC 6749
// section 4.1.1, RFC 7636 and RFC 8707).
type AuthorizeParams struct {
	ResponseType        string
	ClientID            string
	RedirectURI         string
	Scope               string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	// Resources are the "resource" parameters; at most one distinct value,
	// which must be the server's resource. Empty means the server's
	// resource.
	Resources []string
	// Repeated names the single-valued parameters that were sent more than
	// once. [AuthorizeParamsFromQuery] fills it; [Server.Authorize] refuses
	// a request with a non-empty list (RFC 6749 section 3.1) with an error
	// that is never redirected.
	Repeated []string
}

// singleValued are the authorization request parameters that must not be
// repeated. "resource" may be (RFC 8707).
var singleValued = [...]string{ //nolint:gochecknoglobals // constant list
	"response_type", "client_id", "redirect_uri", "scope", "state", "code_challenge", "code_challenge_method",
}

// AuthorizeParamsFromQuery reads the authorization request parameters from
// a query or form. A single-valued parameter that occurs more than once is
// listed in [AuthorizeParams.Repeated] (its first value is used); Authorize
// then refuses the request.
func AuthorizeParamsFromQuery(q url.Values) AuthorizeParams {
	var repeated []string
	for _, k := range singleValued {
		if len(q[k]) > 1 {
			repeated = append(repeated, k)
		}
	}
	return AuthorizeParams{
		Repeated:            repeated,
		ResponseType:        q.Get("response_type"),
		ClientID:            q.Get("client_id"),
		RedirectURI:         q.Get("redirect_uri"),
		Scope:               q.Get("scope"),
		State:               q.Get("state"),
		CodeChallenge:       q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"),
		Resources:           q["resource"],
	}
}

// Request is a pending authorization request for the consent page.
type Request struct {
	// ClientID, ClientName and ClientURI describe the client. The name
	// and URI are chosen by the client: show them as such.
	ClientID   string
	ClientName string
	ClientURI  string
	// ClientSource says whether the client registered dynamically, is
	// described by a metadata document, is configured statically or is
	// managed by the application. Dynamic and metadata clients are not
	// vetted by anyone; static and managed ones were set up by the operator.
	ClientSource ClientSource
	// RedirectURI is where the user goes after the decision. Show its
	// host: it is what identifies the client.
	RedirectURI string
	// Scopes are the requested scopes with their descriptions.
	Scopes []ScopeInfo
	// Resource is the resource the client asks access to.
	Resource string
	// ExpiresAt is when the request stops being decidable.
	ExpiresAt time.Time
}

// Authorize validates an authorization request and, when it is valid,
// stores it and returns the handle of the consent request: a secret value the
// application keeps in the user's consent page URL or session and passes to
// [Server.Request] and [Server.Decide]. ip is the client address, for rate
// limiting.
//
// It requires response_type=code, PKCE with code_challenge_method=S256, an
// exactly registered redirect_uri, only known scopes the client may request
// (see [Client.Scopes] and [WithIgnoreUnknownScopes]; a limited client that
// names none asks for its whole list), and the server's resource, and refuses repeated single-valued parameters. Errors with a non-empty [Error.RedirectURL] must be sent to the
// client as a redirect; other errors (unknown client or redirect URI) must
// be shown to the user, never redirected to.
func (s *Server[S]) Authorize(ctx context.Context, ip string, p AuthorizeParams) (string, *Error) {
	if e := s.allow(s.cfg.limits.Authorize, ip); e != nil {
		return "", e
	}
	if len(p.Repeated) > 0 {
		// Ambiguous: the redirect URI itself may be one of the repeats, so
		// the error is shown to the user, never redirected.
		s.emit(ctx, Event{Type: EventRejected, IP: ip, Reason: "repeated_parameter"})
		return "", badRequest(CodeInvalidRequest, "parameter "+p.Repeated[0]+" must not be repeated")
	}
	c, e := s.resolveClient(ctx, ip, p.ClientID)
	if e != nil {
		s.emit(ctx, Event{Type: EventRejected, IP: ip, Reason: string(e.Code)})
		return "", e
	}
	if p.RedirectURI == "" || !matchRedirectURI(c.uris, p.RedirectURI, s.cfg.localhost) {
		s.emit(ctx, Event{Type: EventRejected, ClientID: c.id, IP: ip, Reason: "redirect_uri"})
		return "", badRequest(CodeInvalidRequest, "redirect_uri does not match a registered URI")
	}
	fail := func(code ErrorCode, desc string) (string, *Error) {
		e := badRequest(code, desc)
		if len(p.State) <= maxStateLen {
			e.redirect, e.state, e.issuer = p.RedirectURI, p.State, s.cfg.issuer
		}
		s.emit(ctx, Event{Type: EventRejected, ClientID: c.id, IP: ip, Reason: string(code)})
		return "", e
	}
	if len(p.State) > maxStateLen {
		return "", badRequest(CodeInvalidRequest, "state is too long")
	}
	if p.ResponseType != "code" {
		return fail(CodeUnsupportedResponseType, "response_type must be code")
	}
	if p.CodeChallenge == "" {
		return fail(CodeInvalidRequest, "code_challenge is required (PKCE)")
	}
	if p.CodeChallengeMethod != "S256" {
		return fail(CodeInvalidRequest, "code_challenge_method must be S256")
	}
	if !challengeRE.MatchString(p.CodeChallenge) {
		return fail(CodeInvalidRequest, "code_challenge is not a SHA-256 digest in base64url")
	}
	scopes, se := s.requestScopes(p.Scope, c.scopes)
	if se != nil {
		return fail(se.Code, se.Description)
	}
	if !s.resourceMatches(p.Resources) {
		return fail(CodeInvalidTarget, "resource is not served by this server")
	}
	handle, digest, err := s.newSecret(s.fmtHandle)
	if err != nil {
		return "", internalError("request handle", err)
	}
	now := s.now()
	req := PendingRequest{
		ClientID: c.id, ClientName: c.name, ClientURI: c.uri, ClientSource: c.source, NoRefresh: c.noRefresh,
		RedirectURI: p.RedirectURI, State: p.State, CodeChallenge: p.CodeChallenge,
		Scopes: scopes, Resource: s.resource, CreatedAt: now, ExpiresAt: now.Add(s.cfg.ttls.Request),
	}
	if err := s.st.PutRequest(ctx, digest, req); err != nil {
		if errors.Is(err, ErrStoreFull) {
			return "", rateLimited(cimdBusyRetryAfter)
		}
		return "", internalError("put request", err)
	}
	s.emit(ctx, Event{Type: EventAuthorize, ClientID: c.id, IP: ip})
	return handle, nil
}

// resourceMatches reports whether every given resource names the server's.
func (s *Server[S]) resourceMatches(resources []string) bool {
	for _, r := range resources {
		if c, ok := canonicalResource(r); !ok || c != s.resource {
			return false
		}
	}
	return true
}

// Request returns the pending request for the consent page. It returns
// [ErrUnknownRequest] when the handle is unknown, expired or already decided,
// and wrapped when a managed client was deleted, or lost the request's
// redirect URI or one of its scopes, while the request waited, so that the
// page does not open for it. Store errors are returned wrapped.
func (s *Server[S]) Request(ctx context.Context, handle string) (*Request, error) {
	pr, err := s.pending(ctx, s.st, handle, false)
	if err != nil {
		return nil, err
	}
	if _, err := s.direct().stillManaged(ctx, pr); err != nil {
		return nil, err
	}
	out := &Request{
		ClientID: pr.ClientID, ClientName: pr.ClientName, ClientURI: pr.ClientURI,
		ClientSource: pr.ClientSource, RedirectURI: pr.RedirectURI, Resource: pr.Resource,
		ExpiresAt: pr.ExpiresAt,
	}
	for _, name := range pr.Scopes {
		out.Scopes = append(out.Scopes, ScopeInfo{Name: name, Description: s.scopeNames[name]})
	}
	return out, nil
}

// pending loads (and optionally takes) a pending request by handle.
func (s *Server[S]) pending(ctx context.Context, st records[S], handle string, take bool) (PendingRequest, error) {
	digests := s.lookupDigests(s.fmtHandle, handle)
	if digests == nil {
		return PendingRequest{}, ErrUnknownRequest
	}
	get := func(d []byte) (PendingRequest, error) { return st.Request(ctx, d) }
	if take {
		get = func(d []byte) (PendingRequest, error) { return st.TakeRequest(ctx, d) }
	}
	pr, err := find(digests, get)
	if errors.Is(err, ErrNotFound) {
		return PendingRequest{}, ErrUnknownRequest
	}
	if err != nil {
		return PendingRequest{}, wrapOp("get request", err)
	}
	if !s.now().Before(pr.ExpiresAt) {
		return PendingRequest{}, ErrUnknownRequest
	}
	return pr, nil
}

// Decision is the signed-in user's answer to a pending request.
type Decision[S any] struct {
	// UserID is the authenticated user. It is required.
	UserID string
	// Approve is true to grant access, false to deny it.
	Approve bool
	// Payload is the application's payload for the grant, see
	// [Grant.Scope]. It is ignored for a denial.
	Payload S
	// Scopes chooses which of the requested scopes to grant; the zero
	// value grants all of them. It is ignored for a denial.
	Scopes ScopeChoice
	// GrantTTL is the absolute life of the grant: zero means the server's
	// ([TTLs.Grant]), [NoExpiry] no end date. It is ignored for a denial.
	GrantTTL time.Duration
}

// DecisionResult is the outcome of a recorded [Decision].
type DecisionResult struct {
	// RedirectURL is where to send the user agent: the client's redirect
	// URI with an authorization code or access_denied, plus state and the
	// issuer (RFC 9207). It holds the code: do not log it.
	RedirectURL string
	// ClientID is the client the request was from.
	ClientID string
	// GrantID is the new grant, or "" for a denial.
	GrantID string
}

var errEmptyUserID = reasonError("oauth: decide: empty user ID")

// Decide records the signed-in user's decision on a pending request and
// returns the URL to send the user agent to: the client's redirect URI with
// an authorization code (approve) or access_denied (deny), plus state and the
// issuer (RFC 9207). userID must be the authenticated user; scope is the
// application's payload for the grant, stored with it. The request is
// consumed: a second Decide with the same handle returns
// [ErrUnknownRequest]. It is [Server.DecideWith] returning only the URL.
func (s *Server[S]) Decide(ctx context.Context, handle, userID string, approve bool, scope S) (string, error) {
	r, err := s.DecideWith(ctx, handle, Decision[S]{UserID: userID, Approve: approve, Payload: scope})
	return r.RedirectURL, err
}

// DecideWith records a decision on a pending request, as [Server.Decide]
// describes, and also reports the client and the new grant. It returns
// [ErrUnknownRequest] when the handle is unknown, expired or already decided,
// an error for an empty user ID, [ErrScopeChoice] wrapped for an invalid
// [Decision.Scopes], [ErrUnknownRequest] wrapped when a managed client was
// deleted, or lost the request's redirect URI or one of its scopes, while the
// request waited (no grant is made), [ErrInvalidOption] wrapped for a negative GrantTTL other
// than [NoExpiry] or for NoExpiry without a [GrantStore], and store errors
// wrapped. An invalid choice or TTL leaves the request pending. With
// [WithTransactor] it runs in one transaction: on an error nothing is stored
// and the request can be decided again.
func (s *Server[S]) DecideWith(ctx context.Context, handle string, d Decision[S]) (DecisionResult, error) {
	if d.UserID == "" {
		return DecisionResult{}, errEmptyUserID
	}
	if s.cfg.transactor != nil {
		// Do not open a write transaction for a handle that is not there.
		if _, err := s.pending(ctx, s.st, handle, false); err != nil {
			return DecisionResult{}, err
		}
	}
	var out DecisionResult
	err := s.atomically(ctx, "oauth.decide", func(c change[S]) (err error) {
		out, err = c.decide(ctx, handle, d)
		return err
	})
	if err != nil {
		return DecisionResult{}, err
	}
	return out, nil
}

// DecideTx is [Server.DecideWith] in the caller's transaction: the request is
// taken and the grant and the code are written through q. It returns
// [ErrTxUnsupported] when the store does not implement [TxStore], and the
// errors of DecideWith. On any error, a failing [WithAuditTx] hook included,
// roll the transaction back: the request can then be decided again. Send the
// user to the result's URL only after the commit.
func (s *Server[S]) DecideTx(ctx context.Context, q TxQuerier, handle string, d Decision[S]) (DecisionResult, error) {
	c, err := s.within(q)
	if err != nil {
		return DecisionResult{}, err
	}
	if d.UserID == "" {
		return DecisionResult{}, errEmptyUserID
	}
	return c.decide(ctx, handle, d)
}

func (c change[S]) decide(ctx context.Context, handle string, d Decision[S]) (DecisionResult, error) {
	s := c.s
	none := DecisionResult{}
	// Check the decision before the request is taken, so that an invalid
	// one leaves it pending. The request does not change while it is.
	var ttl time.Duration
	if d.Approve {
		var err error
		if ttl, err = s.grantTTL(d.GrantTTL); err != nil {
			return none, err
		}
		if d.Scopes.limited {
			peek, err := s.pending(ctx, c.st, handle, false)
			if err != nil {
				return none, err
			}
			if _, err := d.Scopes.apply(peek.Scopes); err != nil {
				return none, err
			}
		}
	}
	pr, err := s.pending(ctx, c.st, handle, true)
	if err != nil {
		return none, err
	}
	if pr, err = c.stillManaged(ctx, pr); err != nil {
		return none, err
	}
	if !d.Approve {
		if err := c.changed(ctx, Event{Type: EventDenied, ClientID: pr.ClientID, UserID: d.UserID}); err != nil {
			return none, wrapOp("decide", err)
		}
		e := newError(CodeAccessDenied, 400, "the user denied the request")
		e.redirect, e.state, e.issuer = pr.RedirectURI, pr.State, s.cfg.issuer
		return DecisionResult{RedirectURL: e.RedirectURL(), ClientID: pr.ClientID}, nil
	}
	now := s.now()
	scopes, err := d.Scopes.apply(pr.Scopes)
	if err != nil {
		return none, err
	}
	var expires time.Time
	if ttl != NoExpiry {
		expires = now.Add(ttl)
	}
	grantID, err := generateID(s.cfg.newGrantID)
	if err != nil {
		return none, wrapOp("grant id", err)
	}
	// PutGrant replaces a grant with the same ID, which would hand the tokens
	// of one user's grant to another's. Random IDs need no check.
	if s.cfg.newGrantID != nil {
		switch _, err := c.st.Grant(ctx, grantID); {
		case err == nil:
			return none, wrapOp("grant id", reasonError("the ID generator returned an ID in use"))
		case !errors.Is(err, ErrNotFound):
			return none, wrapOp("get grant", err)
		}
	}
	g := Grant[S]{
		ID: grantID, ClientID: pr.ClientID, ClientName: pr.ClientName, UserID: d.UserID,
		Resource: pr.Resource, Scopes: scopes, Scope: d.Payload, NoRefresh: pr.NoRefresh,
		CreatedAt: now, ExpiresAt: expires,
	}
	if err := c.st.PutGrant(ctx, g); err != nil {
		return none, wrapOp("put grant", err)
	}
	code, digest, err := s.newSecret(s.fmtCode)
	if err != nil {
		return none, wrapOp("code", err)
	}
	rec := CodeRecord{
		GrantID: g.ID, ClientID: pr.ClientID, RedirectURI: pr.RedirectURI, CodeChallenge: pr.CodeChallenge,
		CreatedAt: now, ExpiresAt: now.Add(s.cfg.ttls.Code),
	}
	if err := c.st.PutCode(ctx, digest, rec); err != nil {
		return none, wrapOp("put code", err)
	}
	// Without a transaction, a client deleted since the check above may
	// have had its grants revoked before this one was stored.
	if !c.inTx {
		if _, err := c.stillManaged(ctx, pr); err != nil {
			// Only a client that is really gone is recorded as deleted.
			var reason string
			if errors.Is(err, errClientGone) {
				reason = RevokedClientDeleted
			}
			if _, rerr := c.revokeOne(context.WithoutCancel(ctx), g.ID, reason); rerr != nil {
				return none, errors.Join(err, wrapOp("revoke grant", rerr))
			}
			return none, err
		}
	}
	if err := c.markClientUsed(ctx, pr); err != nil {
		return none, wrapOp("mark client used", err)
	}
	if err := c.changed(ctx, Event{Type: EventApproved, ClientID: pr.ClientID, UserID: d.UserID, GrantID: g.ID}); err != nil {
		return none, wrapOp("decide", err)
	}
	u, err := url.Parse(pr.RedirectURI)
	if err != nil {
		return none, wrapOp("redirect uri", err)
	}
	q := u.Query()
	q.Set("code", code)
	if pr.State != "" {
		q.Set("state", pr.State)
	}
	q.Set("iss", s.cfg.issuer)
	u.RawQuery = q.Encode()
	return DecisionResult{RedirectURL: u.String(), ClientID: pr.ClientID, GrantID: g.ID}, nil
}

// grantTTL returns the life of a grant a decision asked d for.
func (s *Server[S]) grantTTL(d time.Duration) (time.Duration, error) {
	if d == 0 {
		d = s.cfg.ttls.Grant
	}
	if d == NoExpiry {
		if _, ok := s.st.(GrantStore[S]); !ok {
			return 0, fmt.Errorf("%w: NoExpiry needs a store that implements GrantStore", ErrInvalidOption)
		}
		return d, nil
	}
	if d < 0 {
		return 0, fmt.Errorf("%w: negative grant TTL", ErrInvalidOption)
	}
	return d, nil
}

// errClientGone is what stillManaged returns for a deleted client.
var errClientGone = fmt.Errorf("%w: the client was deleted", ErrUnknownRequest)

// stillManaged checks that the managed client of a pending request still
// exists, has the request's redirect URI and may still ask for its scopes, so
// that a client deleted or changed during consent gets neither a grant nor a
// redirect. It returns pr with NoRefresh as the client has it now.
func (c change[S]) stillManaged(ctx context.Context, pr PendingRequest) (PendingRequest, error) {
	if pr.ClientSource != SourceManaged {
		return pr, nil
	}
	cl, err := c.st.Client(ctx, pr.ClientID)
	switch {
	case errors.Is(err, ErrNotFound), err == nil && !cl.Managed:
		return pr, errClientGone
	case err != nil:
		return pr, wrapOp("get client", err)
	case !matchRedirectURI(cl.RedirectURIs, pr.RedirectURI, c.s.cfg.localhost), !allowsScopes(cl.Scopes, pr.Scopes):
		return pr, fmt.Errorf("%w: the client was changed", ErrUnknownRequest)
	}
	pr.NoRefresh = cl.NoRefresh
	return pr, nil
}

// allowsScopes reports whether a client limited to limit (empty: not limited)
// may be granted requested. A limited client is never granted a request without
// scopes, which an application might read as full access.
func allowsScopes(limit, requested []string) bool {
	if len(limit) == 0 {
		return true
	}
	return len(requested) > 0 && !slices.ContainsFunc(requested, func(s string) bool { return !slices.Contains(limit, s) })
}

// markClientUsed stamps a stored client as used, so that the cap on unused
// clients no longer counts a dynamic one. Outside a transaction failures are ignored:
// the grant is already valid, and the worst outcome is that the client stays
// evictable. In a transaction they are returned, except a client that is
// gone, because on some databases a failed statement breaks the whole
// transaction.
func (c change[S]) markClientUsed(ctx context.Context, pr PendingRequest) error {
	if (pr.ClientSource != SourceDynamic && pr.ClientSource != SourceManaged) || strings.TrimSpace(pr.ClientID) == "" {
		return nil
	}
	if c.secrets != nil {
		// Touch only LastUsedAt, so that a concurrent secret rotation is
		// not overwritten.
		err := c.secrets.MarkClientUsed(ctx, pr.ClientID, c.s.now())
		if c.inTx && err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		return nil
	}
	// Never write a whole managed client back: it could restore a deleted
	// or just updated one.
	if pr.ClientSource == SourceManaged {
		return nil
	}
	cl, err := c.st.Client(ctx, pr.ClientID)
	if err != nil {
		return nil //nolint:nilerr // best effort outside a transaction
	}
	cl.LastUsedAt = c.s.now()
	_ = c.st.PutClient(ctx, cl)
	return nil
}
