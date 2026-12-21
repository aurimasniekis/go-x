package oauth

import (
	"context"
	"errors"
	"net/url"
	"regexp"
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
	// described by a metadata document or is configured statically.
	// Dynamic and metadata clients are not vetted by anyone.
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
// exactly registered redirect_uri, only known scopes, and the server's
// resource, and refuses repeated single-valued parameters. Errors with a non-empty [Error.RedirectURL] must be sent to the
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
	scopes, se := s.parseScopes(p.Scope)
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
// [ErrUnknownRequest] when the handle is unknown, expired or already decided.
func (s *Server[S]) Request(ctx context.Context, handle string) (*Request, error) {
	pr, _, err := s.pending(ctx, handle, false)
	if err != nil {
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
func (s *Server[S]) pending(ctx context.Context, handle string, take bool) (PendingRequest, [][]byte, error) {
	digests := s.lookupDigests(s.fmtHandle, handle)
	if digests == nil {
		return PendingRequest{}, nil, ErrUnknownRequest
	}
	get := func(d []byte) (PendingRequest, error) { return s.st.Request(ctx, d) }
	if take {
		get = func(d []byte) (PendingRequest, error) { return s.st.TakeRequest(ctx, d) }
	}
	pr, err := find(digests, get)
	if errors.Is(err, ErrNotFound) {
		return PendingRequest{}, nil, ErrUnknownRequest
	}
	if err != nil {
		return PendingRequest{}, nil, wrapOp("get request", err)
	}
	if !s.now().Before(pr.ExpiresAt) {
		return PendingRequest{}, nil, ErrUnknownRequest
	}
	return pr, digests, nil
}

// Decide records the signed-in user's decision on a pending request and
// returns the URL to send the user agent to: the client's redirect URI with
// an authorization code (approve) or access_denied (deny), plus state and the
// issuer (RFC 9207). userID must be the authenticated user; scope is the
// application's payload for the grant, stored with it. The request is
// consumed: a second Decide with the same handle returns
// [ErrUnknownRequest].
func (s *Server[S]) Decide(ctx context.Context, handle, userID string, approve bool, scope S) (string, error) {
	if userID == "" {
		return "", reasonError("oauth: decide: empty user ID")
	}
	pr, _, err := s.pending(ctx, handle, true)
	if err != nil {
		return "", err
	}
	if !approve {
		s.emit(ctx, Event{Type: EventDenied, ClientID: pr.ClientID, UserID: userID})
		e := newError(CodeAccessDenied, 400, "the user denied the request")
		e.redirect, e.state, e.issuer = pr.RedirectURI, pr.State, s.cfg.issuer
		return e.RedirectURL(), nil
	}
	now := s.now()
	grantID, err := newID()
	if err != nil {
		return "", wrapOp("grant id", err)
	}
	g := Grant[S]{
		ID: grantID, ClientID: pr.ClientID, ClientName: pr.ClientName, UserID: userID,
		Resource: pr.Resource, Scopes: pr.Scopes, Scope: scope, NoRefresh: pr.NoRefresh,
		CreatedAt: now, ExpiresAt: now.Add(s.cfg.ttls.Grant),
	}
	if err := s.st.PutGrant(ctx, g); err != nil {
		return "", wrapOp("put grant", err)
	}
	code, digest, err := s.newSecret(s.fmtCode)
	if err != nil {
		return "", wrapOp("code", err)
	}
	rec := CodeRecord{
		GrantID: g.ID, ClientID: pr.ClientID, RedirectURI: pr.RedirectURI, CodeChallenge: pr.CodeChallenge,
		CreatedAt: now, ExpiresAt: now.Add(s.cfg.ttls.Code),
	}
	if err := s.st.PutCode(ctx, digest, rec); err != nil {
		return "", wrapOp("put code", err)
	}
	s.markClientUsed(ctx, pr)
	s.emit(ctx, Event{Type: EventApproved, ClientID: pr.ClientID, UserID: userID, GrantID: g.ID})
	u, err := url.Parse(pr.RedirectURI)
	if err != nil {
		return "", wrapOp("redirect uri", err)
	}
	q := u.Query()
	q.Set("code", code)
	if pr.State != "" {
		q.Set("state", pr.State)
	}
	q.Set("iss", s.cfg.issuer)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// markClientUsed stamps a dynamic client as used so that the cap on unused
// clients no longer counts it. Failures are ignored: the grant is already
// valid, and the worst outcome is that the client stays evictable.
func (s *Server[S]) markClientUsed(ctx context.Context, pr PendingRequest) {
	if pr.ClientSource != SourceDynamic || strings.TrimSpace(pr.ClientID) == "" {
		return
	}
	if st, ok := s.st.(ClientSecretStore); ok {
		// Touch only LastUsedAt, so that a concurrent secret rotation is
		// not overwritten.
		_ = st.MarkClientUsed(ctx, pr.ClientID, s.now())
		return
	}
	c, err := s.st.Client(ctx, pr.ClientID)
	if err != nil {
		return
	}
	c.LastUsedAt = s.now()
	_ = s.st.PutClient(ctx, c)
}
