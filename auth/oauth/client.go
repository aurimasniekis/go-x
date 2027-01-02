package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// Limits on client metadata.
const (
	maxRedirectURIs   = 10
	maxClientNameLen  = 100
	maxClientURILen   = 512
	maxMetadataBytes  = 32 << 10
	maxClientIDURLLen = 1024
	defaultClientName = "Unnamed client"
	metadataTimeout   = 4 * time.Second

	// Metadata document cache and fetch limits.
	cimdMaxEntries     = 256
	cimdMaxFetches     = 8
	cimdFetchesPerIP   = 2
	cimdMaxNegative    = 64
	cimdDefaultTTL     = time.Minute
	cimdMaxTTL         = 5 * time.Minute
	cimdNegativeTTL    = 30 * time.Second
	cimdBusyRetryAfter = 5 * time.Second
)

// errFetchBusy means too many metadata document fetches are in flight.
var errFetchBusy = errors.New("too many metadata document fetches in flight")

// Registration is the client metadata of dynamic client registration
// (RFC 7591), as sent by a client and as returned by [Server.Register].
// Clients are public (token_endpoint_auth_method "none") unless the server
// allows confidential ones, see [WithConfidentialClients].
type Registration struct {
	// ClientID is set in the response.
	ClientID string `json:"client_id,omitempty"`
	// ClientIDIssuedAt is set in the response, in Unix seconds.
	ClientIDIssuedAt int64 `json:"client_id_issued_at,omitempty"`
	// ClientName is shown to the user on the consent page.
	ClientName string `json:"client_name,omitempty"`
	// ClientURI is the client's home page (https).
	ClientURI string `json:"client_uri,omitempty"`
	// RedirectURIs are required: one to ten valid redirect URIs.
	RedirectURIs []string `json:"redirect_uris"`
	// TokenEndpointAuthMethod must be "none" or empty, or, with
	// [WithConfidentialClients], "client_secret_basic" or
	// "client_secret_post". Empty means "none".
	TokenEndpointAuthMethod string `json:"token_endpoint_auth_method,omitempty"`
	// GrantTypes defaults to authorization_code and refresh_token.
	GrantTypes []string `json:"grant_types,omitempty"`
	// ResponseTypes defaults to "code".
	ResponseTypes []string `json:"response_types,omitempty"`
	// Scope is the space-separated scopes the client intends to use; it
	// must name known scopes, unless [WithIgnoreUnknownScopes] drops the
	// others. With a [GrantStore] it limits what the client may request
	// later, see [Client.Scopes].
	Scope string `json:"scope,omitempty"`
	// ClientSecret is set in the response to a confidential client, only
	// this once. It is ignored in a request.
	ClientSecret string `json:"client_secret,omitempty"`
	// ClientSecretExpiresAt is set in the response together with
	// ClientSecret; 0 means that the secret does not expire.
	ClientSecretExpiresAt *int64 `json:"client_secret_expires_at,omitempty"`
}

// resolved is a client as authorization needs it.
type resolved struct {
	id     string
	name   string
	uri    string
	source ClientSource
	uris   []string
	// noRefresh: the client registered grant_types without refresh_token.
	noRefresh bool
	// scopes are the scopes the client is limited to; empty: every scope.
	scopes []string
}

// noRefresh reports whether grant types, when given, leave out refresh_token.
func noRefresh(grants []string) bool {
	return len(grants) > 0 && !slices.Contains(grants, "refresh_token")
}

// metadataError explains why client metadata was refused.
type metadataError struct {
	code   ErrorCode
	reason string
}

func (p *metadataError) Error() string { return p.reason }

func problem(code ErrorCode, format string, a ...any) *metadataError {
	return &metadataError{code: code, reason: fmt.Sprintf(format, a...)}
}

// cleanMetadata validates the metadata shared by dynamic registration and
// metadata documents and returns the normalized pieces. secrets allows the
// client secret authentication methods.
func cleanMetadata(name, clientURI string, uris []string, authMethod string, grants, responses []string, secrets bool, hosts []string, localhost bool) (cleanName string, cleanURIs []string, p *metadataError) {
	switch {
	case authMethod == "" || authMethod == authNone:
	case secrets && (authMethod == authSecretBasic || authMethod == authSecretPost):
	case secrets:
		return "", nil, problem(CodeInvalidClientMetadata, "unsupported token_endpoint_auth_method")
	default:
		return "", nil, problem(CodeInvalidClientMetadata, "only token_endpoint_auth_method \"none\" is supported")
	}
	for _, g := range grants {
		if g != "authorization_code" && g != "refresh_token" {
			return "", nil, problem(CodeInvalidClientMetadata, "unsupported grant type")
		}
	}
	if len(grants) > 0 && !slices.Contains(grants, "authorization_code") {
		return "", nil, problem(CodeInvalidClientMetadata, "grant_types must include authorization_code")
	}
	for _, r := range responses {
		if r != "code" {
			return "", nil, problem(CodeInvalidClientMetadata, "unsupported response type")
		}
	}
	if len(uris) == 0 || len(uris) > maxRedirectURIs {
		return "", nil, problem(CodeInvalidRedirectURI, "redirect_uris needs between 1 and %d entries", maxRedirectURIs)
	}
	for _, u := range uris {
		if _, err := parseRedirectURI(u, hosts, localhost); err != nil {
			return "", nil, problem(CodeInvalidRedirectURI, "%s", strings.TrimPrefix(err.Error(), ErrInvalidRedirectURI.Error()+": "))
		}
	}
	cleanURIs = dedupe(uris)
	if clientURI != "" {
		u, err := url.Parse(clientURI)
		if err != nil || len(clientURI) > maxClientURILen || u.Scheme != "https" || u.Host == "" || u.User != nil || !printable(clientURI) {
			return "", nil, problem(CodeInvalidClientMetadata, "client_uri must be an https URL")
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = defaultClientName
	}
	if utf8.RuneCountInString(name) > maxClientNameLen || !printable(name) {
		return "", nil, problem(CodeInvalidClientMetadata, "client_name is too long or has control characters")
	}
	return name, cleanURIs, nil
}

func dedupe(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// printable reports whether s is valid UTF-8 without control, format or
// line-breaking characters, so that it cannot spoof or break the consent page.
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

// Register registers a client (RFC 7591) and returns its metadata with the
// new client_id and, for a confidential client (see
// [WithConfidentialClients]), its client_secret. ip is the client's address, for rate limiting.
// Registration must be enabled with [WithDCR]; otherwise it returns an error
// with status 404.
//
// Errors: invalid_redirect_uri and invalid_client_metadata (status 400) for
// bad metadata, temporarily_unavailable (429) when rate limited,
// server_error (500) when the store fails. When the number of unused clients
// reaches the cap, the oldest unused ones are evicted to make room. With
// [WithTransactor] the eviction and the new client are one transaction.
func (s *Server[S]) Register(ctx context.Context, ip string, in Registration) (*Registration, *Error) {
	if !s.cfg.dcr {
		return nil, newError(CodeInvalidRequest, 404, "dynamic client registration is not enabled")
	}
	if e := s.allow(s.cfg.limits.Register, ip); e != nil {
		return nil, e
	}
	name, uris, p := cleanMetadata(in.ClientName, in.ClientURI, in.RedirectURIs, in.TokenEndpointAuthMethod, in.GrantTypes, in.ResponseTypes, s.cfg.confidential, s.cfg.redirectHosts, s.cfg.localhost)
	if p != nil {
		return nil, badRequest(p.code, p.reason)
	}
	scope, e := s.cleanScope(in.Scope)
	if e != nil {
		return nil, badRequest(CodeInvalidClientMetadata, e.Description)
	}
	var out *Registration
	err := s.atomically(ctx, "oauth.register", func(c change[S]) error {
		var e *Error
		if out, e = c.register(ctx, ip, in, name, uris, scope); e != nil {
			return e
		}
		return nil
	})
	if err != nil {
		return nil, asError(err)
	}
	return out, nil
}

// register stores a new client from validated metadata, evicting unused ones
// first when at the cap.
func (c change[S]) register(ctx context.Context, ip string, in Registration, name string, uris []string, scope string) (*Registration, *Error) {
	s := c.s
	n, err := c.st.CountUnusedClients(ctx)
	if err != nil {
		return nil, internalError("count unused clients", err)
	}
	if n >= s.cfg.maxUnused {
		if err := c.st.EvictOldestUnused(ctx, n-s.cfg.maxUnused+1); err != nil {
			return nil, internalError("evict unused clients", err)
		}
		if err := c.changed(ctx, Event{Type: EventClientEvicted, IP: ip, Reason: "unused cap"}); err != nil {
			return nil, internalError("register", err)
		}
	}
	method, idFormat := authNone, s.fmtClient
	if in.TokenEndpointAuthMethod == authSecretBasic || in.TokenEndpointAuthMethod == authSecretPost {
		method, idFormat = in.TokenEndpointAuthMethod, s.fmtConfidential
	}
	id, err := idFormat.New(nil)
	if err != nil {
		return nil, internalError("client id", err)
	}
	now := s.now()
	cl := Client{ID: id, Name: name, URI: in.ClientURI, RedirectURIs: uris, CreatedAt: now, NoRefresh: noRefresh(in.GrantTypes)}
	var secret string
	var secretExpiresAt *int64
	if method != authNone {
		cl.AuthMethod = method
		secret, cl.SecretDigest, err = s.newSecret(s.fmtSecret)
		if err != nil {
			return nil, internalError("client secret", err)
		}
		secretExpiresAt = new(int64) // 0: it does not expire
	}
	// Only a GrantStore promises to keep the limit; without one the scope
	// is only echoed.
	if _, ok := s.st.(GrantStore[S]); ok {
		cl.Scopes = strings.Fields(scope)
	}
	if err := c.st.PutClient(ctx, cl); err != nil {
		return nil, internalError("put client", err)
	}
	if err := c.changed(ctx, Event{Type: EventClientRegistered, ClientID: id, IP: ip}); err != nil {
		return nil, internalError("register", err)
	}
	grants := in.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	return &Registration{
		ClientID: id, ClientIDIssuedAt: now.Unix(), ClientName: name, ClientURI: in.ClientURI,
		RedirectURIs: uris, TokenEndpointAuthMethod: method, GrantTypes: grants,
		ResponseTypes: []string{"code"}, Scope: scope, ClientSecret: secret, ClientSecretExpiresAt: secretExpiresAt,
	}, nil
}

// cleanScope parses a scope parameter into a normalized string, refusing or
// dropping unknown scopes.
func (s *Server[S]) cleanScope(raw string) (string, *Error) {
	list, e := s.parseScopes(raw, nil)
	if e != nil {
		return "", e
	}
	return strings.Join(list, " "), nil
}

// requestScopes returns the scopes of an authorization request of a client
// limited to limit (empty: not limited). A limited client never gets a request
// without scopes, which an application might read as full access.
func (s *Server[S]) requestScopes(raw string, limit []string) ([]string, *Error) {
	out, e := s.parseScopes(raw, limit)
	if e != nil || len(out) > 0 || len(limit) == 0 {
		return out, e
	}
	// The server may have dropped a scope the client still lists.
	for _, name := range limit {
		if _, ok := s.scopeNames[name]; ok && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil, badRequest(CodeInvalidScope, "the client may not request any scope")
	}
	return out, nil
}

// parseScopes splits a space-separated scope list and drops duplicates. A
// scope the server does not know, or one outside a non-empty limit, is refused,
// or dropped with [WithIgnoreUnknownScopes].
func (s *Server[S]) parseScopes(raw string, limit []string) ([]string, *Error) {
	if len(raw) > 2048 {
		return nil, badRequest(CodeInvalidScope, "scope is too long")
	}
	var out []string
	for f := range strings.FieldsSeq(raw) {
		_, known := s.scopeNames[f]
		if !known || (len(limit) > 0 && !slices.Contains(limit, f)) {
			if s.cfg.ignoreUnknown {
				continue
			}
			if !known {
				return nil, badRequest(CodeInvalidScope, "unknown scope")
			}
			return nil, badRequest(CodeInvalidScope, "the client may not request this scope")
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, nil
}

// looksLikeURL reports whether a client_id is a metadata document URL.
func looksLikeURL(id string) bool {
	return strings.HasPrefix(id, "https://") || strings.HasPrefix(id, "http://")
}

// resolveClient finds the client for an authorization request. Errors are
// not redirectable: an unknown client cannot be trusted with a redirect.
func (s *Server[S]) resolveClient(ctx context.Context, ip, id string) (*resolved, *Error) {
	if id == "" {
		return nil, badRequest(CodeInvalidRequest, "client_id is required")
	}
	if len(id) > maxClientIDURLLen {
		return nil, badRequest(CodeInvalidRequest, "unknown client")
	}
	if c, ok := s.static[id]; ok {
		return &resolved{id: id, name: c.name, source: SourceStatic, uris: c.uris, scopes: c.scopes}, nil
	}
	if s.cimd != nil && looksLikeURL(id) {
		c, err := s.cimd.fetch(ctx, ratelimit.IPKey(ip), id)
		if errors.Is(err, errFetchBusy) {
			return nil, rateLimited(cimdBusyRetryAfter)
		}
		if err != nil {
			if mp, ok := errors.AsType[*metadataError](err); ok {
				return nil, badRequest(CodeInvalidRequest, "invalid client metadata document: "+mp.reason)
			}
			return nil, badRequest(CodeInvalidRequest, "client metadata document could not be fetched")
		}
		return c, nil
	}
	if (s.cfg.dcr || s.cfg.managed) && s.stored(id) {
		c, err := s.st.Client(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, badRequest(CodeInvalidRequest, "unknown client")
		}
		if err != nil {
			return nil, internalError("get client", err)
		}
		// Each kind is known only while its option is on.
		source, on := SourceDynamic, s.cfg.dcr
		if c.Managed {
			source, on = SourceManaged, s.cfg.managed
		}
		if on {
			return &resolved{id: c.ID, name: c.Name, uri: c.URI, source: source, uris: c.RedirectURIs, noRefresh: c.NoRefresh, scopes: c.Scopes}, nil
		}
	}
	return nil, badRequest(CodeInvalidRequest, "unknown client")
}

// cimdFetcher fetches and validates client ID metadata documents through a
// netpolicy client.
type cimdFetcher struct {
	policy netpolicy.Policy
	client *http.Client
	hosts  []string
	// localhost: see [WithLocalhostRedirects].
	localhost bool
	now       func() time.Time
	slots     chan struct{} // limits concurrent fetches

	mu    sync.Mutex
	perIP map[string]int // fetches in flight per requester key
	cache map[string]cimdEntry
}

// cimdEntry is a cached outcome of a fetch: a client or the error.
type cimdEntry struct {
	client  *resolved
	err     error
	expires time.Time
}

func newCIMDFetcher(p netpolicy.Policy, hosts []string, localhost bool, now func() time.Time) *cimdFetcher {
	return &cimdFetcher{
		policy: p, client: p.Client(metadataTimeout), hosts: hosts, localhost: localhost, now: now,
		slots: make(chan struct{}, cimdMaxFetches), cache: map[string]cimdEntry{}, perIP: map[string]int{},
	}
}

// setUserAgent makes every metadata request carry ua. The netpolicy transport
// stays underneath, with its checks of the dialed address.
func (f *cimdFetcher) setUserAgent(ua string) {
	c := *f.client
	c.Transport = userAgent{next: c.Transport, value: ua}
	f.client = &c
}

// userAgent is a [http.RoundTripper] that sets the User-Agent header.
type userAgent struct {
	next  http.RoundTripper
	value string
}

// RoundTrip implements [http.RoundTripper].
func (u userAgent) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", u.value)
	return u.next.RoundTrip(r) //nolint:wrapcheck // a RoundTripper passes the transport's error on
}

// validUserAgent reports whether ua can be sent as a User-Agent header.
func validUserAgent(ua string) bool {
	if ua == "" || len(ua) > maxUserAgentLen {
		return false
	}
	for i := range len(ua) {
		if ua[i] < 0x20 || ua[i] > 0x7e {
			return false
		}
	}
	return true
}

// cacheTTL returns how long a fetched document may be reused: its
// Cache-Control max-age, capped, or a default. Zero means do not cache.
func cacheTTL(h http.Header) time.Duration {
	ttl := cimdDefaultTTL
	for _, v := range h.Values("Cache-Control") {
		for d := range strings.SplitSeq(strings.ToLower(v), ",") {
			d = strings.TrimSpace(d)
			switch {
			case d == "no-store" || d == "no-cache":
				return 0
			case strings.HasPrefix(d, "max-age="):
				n, err := strconv.Atoi(strings.TrimPrefix(d, "max-age="))
				if err != nil || n <= 0 {
					return 0
				}
				ttl = time.Duration(min(n, int(cimdMaxTTL/time.Second))) * time.Second
			}
		}
	}
	return min(ttl, cimdMaxTTL)
}

func (f *cimdFetcher) cached(id string) (cimdEntry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.cache[id]
	if ok && !f.now().Before(e.expires) {
		delete(f.cache, id)
		return cimdEntry{}, false
	}
	return e, ok
}

func (f *cimdFetcher) store(id string, e cimdEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.cache[id]; !ok {
		now := f.now()
		negatives := 0
		if len(f.cache) >= cimdMaxEntries || e.err != nil {
			for k, v := range f.cache {
				switch {
				case !now.Before(v.expires):
					delete(f.cache, k)
				case v.err != nil:
					negatives++
				}
			}
		}
		if e.err != nil && negatives >= cimdMaxNegative {
			return // failures have their own small budget
		}
		if len(f.cache) >= cimdMaxEntries {
			if e.err != nil {
				return
			}
			// A positive entry evicts a negative one, never the reverse.
			for k, v := range f.cache {
				if v.err != nil {
					delete(f.cache, k)
					break
				}
			}
			if len(f.cache) >= cimdMaxEntries {
				return // full of live positives: skip caching, never grow
			}
		}
	}
	f.cache[id] = e
}

// validMetadataClientID checks the shape of a metadata document URL.
func validMetadataClientID(id string) error {
	u, err := url.Parse(id)
	if err != nil || len(id) > maxClientIDURLLen || !printable(id) || strings.ContainsAny(id, "\\ ") {
		return reasonError("not a valid URL")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(id, "#") {
		return reasonError("must not have user information, query or fragment")
	}
	if u.Path == "" || u.Path == "/" {
		return reasonError("must have a path")
	}
	for seg := range strings.SplitSeq(u.EscapedPath(), "/") {
		if seg == "." || seg == ".." || strings.EqualFold(seg, "%2e") || strings.EqualFold(seg, "%2e%2e") {
			return reasonError("must not have dot segments")
		}
	}
	return nil
}

type metadataDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	// TokenEndpointAuthMethodsSupported is not part of RFC 7591; some
	// clients list every method they can use.
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

// publicAuthMethod returns the authentication method to treat the document's
// client with. The client is public when it names "none" or lists it among the
// methods it supports, even if it prefers private_key_jwt.
func (d *metadataDocument) publicAuthMethod() (string, *metadataError) {
	supported := d.TokenEndpointAuthMethodsSupported
	public := slices.Contains(supported, authNone)
	switch method := d.TokenEndpointAuthMethod; {
	case method == "private_key_jwt" && public:
		return authNone, nil
	case method == "" && len(supported) > 0 && !public:
		return "", problem(CodeInvalidClientMetadata, "only token_endpoint_auth_method \"none\" is supported")
	default:
		return method, nil
	}
}

// fetch returns the client described by the document at id, from the cache
// when it holds a fresh outcome (positive or negative), else by downloading
// and validating it. The returned error is a *metadataError for a bad
// document, [errFetchBusy] when too many fetches are in flight, or a
// transport error.
func (f *cimdFetcher) fetch(ctx context.Context, key, id string) (*resolved, error) {
	if err := validMetadataClientID(id); err != nil {
		return nil, problem(CodeInvalidRequest, "%s", err.Error())
	}
	if e, ok := f.cached(id); ok {
		return e.client, e.err
	}
	f.mu.Lock()
	if f.perIP[key] >= cimdFetchesPerIP {
		f.mu.Unlock()
		return nil, errFetchBusy
	}
	f.perIP[key]++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		if f.perIP[key]--; f.perIP[key] <= 0 {
			delete(f.perIP, key)
		}
		f.mu.Unlock()
	}()
	select {
	case f.slots <- struct{}{}:
		defer func() { <-f.slots }()
	default:
		return nil, errFetchBusy
	}
	c, ttl, err := f.download(ctx, id)
	switch {
	case ctx.Err() != nil:
		// A canceled request says nothing about the document.
	case err != nil:
		f.store(id, cimdEntry{err: err, expires: f.now().Add(cimdNegativeTTL)})
	case ttl > 0:
		f.store(id, cimdEntry{client: c, expires: f.now().Add(ttl)})
	}
	return c, err
}

// download fetches and validates the document, returning how long the result
// may be cached.
func (f *cimdFetcher) download(ctx context.Context, id string) (*resolved, time.Duration, error) {
	res, err := f.policy.Fetch(ctx, f.client, id, maxMetadataBytes)
	if err != nil {
		return nil, 0, fmt.Errorf("fetch metadata document: %w", err)
	}
	if ct := res.Header.Get("Content-Type"); ct != "" {
		if mt := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0])); mt != "application/json" && !strings.HasSuffix(mt, "+json") {
			return nil, 0, problem(CodeInvalidRequest, "document is not JSON")
		}
	}
	c, err := parseMetadataDocument(id, res.Body, f.hosts, f.localhost)
	if err != nil {
		return nil, 0, err
	}
	return c, cacheTTL(res.Header), nil
}

// parseMetadataDocument validates the body of a metadata document fetched
// from id.
func parseMetadataDocument(id string, body []byte, hosts []string, localhost bool) (*resolved, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, problem(CodeInvalidRequest, "document is not a JSON object")
	}
	for k := range raw {
		if strings.HasPrefix(k, "client_secret") || k == "jwks" {
			return nil, problem(CodeInvalidRequest, "document must not carry client credentials")
		}
	}
	var doc metadataDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, problem(CodeInvalidRequest, "document has fields of the wrong type")
	}
	if doc.ClientID != id {
		return nil, problem(CodeInvalidRequest, "client_id does not match the document URL")
	}
	method, p := doc.publicAuthMethod()
	if p != nil {
		return nil, p
	}
	// A document describes its client to every server: grant types this one
	// does not offer are ignored.
	grants := slices.DeleteFunc(slices.Clone(doc.GrantTypes), func(g string) bool {
		return g != "authorization_code" && g != "refresh_token"
	})
	if len(doc.GrantTypes) > 0 && !slices.Contains(grants, "authorization_code") {
		return nil, problem(CodeInvalidClientMetadata, "grant_types must include authorization_code")
	}
	name, uris, p := cleanMetadata(doc.ClientName, doc.ClientURI, doc.RedirectURIs, method, grants, doc.ResponseTypes, false, hosts, localhost)
	if p != nil {
		return nil, p
	}
	return &resolved{id: id, name: name, uri: doc.ClientURI, source: SourceMetadata, uris: uris, noRefresh: noRefresh(grants)}, nil
}
