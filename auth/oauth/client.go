package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// Limits on client metadata.
const (
	maxRedirectURIs   = 10
	maxClientNameLen  = 100
	maxClientURILen   = 512
	maxMetadataBytes  = 32 << 10
	maxClientIDURLLen = 1024
	defaultClientName = "Unnamed client"
	metadataTimeout   = 10 * time.Second
)

// Registration is the client metadata of dynamic client registration
// (RFC 7591), as sent by a client and as returned by [Server.Register].
// Only public clients (token_endpoint_auth_method "none") are supported.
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
	// TokenEndpointAuthMethod must be "none" or empty.
	TokenEndpointAuthMethod string `json:"token_endpoint_auth_method,omitempty"`
	// GrantTypes defaults to authorization_code and refresh_token.
	GrantTypes []string `json:"grant_types,omitempty"`
	// ResponseTypes defaults to "code".
	ResponseTypes []string `json:"response_types,omitempty"`
	// Scope is the space-separated scopes the client intends to use; it
	// must name known scopes.
	Scope string `json:"scope,omitempty"`
}

// resolved is a client as authorization needs it.
type resolved struct {
	id     string
	name   string
	uri    string
	source ClientSource
	uris   []string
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
// metadata documents and returns the normalized pieces.
func cleanMetadata(name, clientURI string, uris []string, authMethod string, grants, responses []string, hosts []string) (cleanName string, cleanURIs []string, p *metadataError) {
	if authMethod != "" && authMethod != "none" {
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
		if _, err := parseRedirectURI(u, hosts); err != nil {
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

// Register registers a public client (RFC 7591) and returns its metadata
// with the new client_id. ip is the client's address, for rate limiting.
// Registration must be enabled with [WithDCR]; otherwise it returns an error
// with status 404.
//
// Errors: invalid_redirect_uri and invalid_client_metadata (status 400) for
// bad metadata, temporarily_unavailable (429) when rate limited,
// server_error (500) when the store fails. When the number of unused clients
// reaches the cap, the oldest unused ones are evicted to make room.
func (s *Server[S]) Register(ctx context.Context, ip string, in Registration) (*Registration, *Error) {
	if !s.cfg.dcr {
		return nil, newError(CodeInvalidRequest, 404, "dynamic client registration is not enabled")
	}
	if e := s.allow(s.cfg.limits.Register, ip); e != nil {
		return nil, e
	}
	name, uris, p := cleanMetadata(in.ClientName, in.ClientURI, in.RedirectURIs, in.TokenEndpointAuthMethod, in.GrantTypes, in.ResponseTypes, s.cfg.redirectHosts)
	if p != nil {
		return nil, badRequest(p.code, p.reason)
	}
	scope, e := s.cleanScope(in.Scope)
	if e != nil {
		return nil, badRequest(CodeInvalidClientMetadata, e.Description)
	}
	n, err := s.st.CountUnusedClients(ctx)
	if err != nil {
		return nil, internalError("count unused clients", err)
	}
	if n >= s.cfg.maxUnused {
		if err := s.st.EvictOldestUnused(ctx, n-s.cfg.maxUnused+1); err != nil {
			return nil, internalError("evict unused clients", err)
		}
		s.emit(ctx, Event{Type: EventClientEvicted, IP: ip, Reason: "unused cap"})
	}
	id, err := s.fmtClient.New(nil)
	if err != nil {
		return nil, internalError("client id", err)
	}
	now := s.now()
	c := Client{ID: id, Name: name, URI: in.ClientURI, RedirectURIs: uris, CreatedAt: now}
	if err := s.st.PutClient(ctx, c); err != nil {
		return nil, internalError("put client", err)
	}
	s.emit(ctx, Event{Type: EventClientRegistered, ClientID: id, IP: ip})
	grants := in.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	return &Registration{
		ClientID: id, ClientIDIssuedAt: now.Unix(), ClientName: name, ClientURI: in.ClientURI,
		RedirectURIs: uris, TokenEndpointAuthMethod: "none", GrantTypes: grants,
		ResponseTypes: []string{"code"}, Scope: scope,
	}, nil
}

// cleanScope parses a scope parameter into a normalized string, refusing
// unknown scopes.
func (s *Server[S]) cleanScope(raw string) (string, *Error) {
	list, e := s.parseScopes(raw)
	if e != nil {
		return "", e
	}
	return strings.Join(list, " "), nil
}

// parseScopes splits a space-separated scope list, drops duplicates and
// refuses scopes the server does not know.
func (s *Server[S]) parseScopes(raw string) ([]string, *Error) {
	if len(raw) > 2048 {
		return nil, badRequest(CodeInvalidScope, "scope is too long")
	}
	var out []string
	for f := range strings.FieldsSeq(raw) {
		if _, ok := s.scopeNames[f]; !ok {
			return nil, badRequest(CodeInvalidScope, "unknown scope")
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
func (s *Server[S]) resolveClient(ctx context.Context, id string) (*resolved, *Error) {
	if id == "" {
		return nil, badRequest(CodeInvalidRequest, "client_id is required")
	}
	if len(id) > maxClientIDURLLen {
		return nil, badRequest(CodeInvalidRequest, "unknown client")
	}
	if c, ok := s.static[id]; ok {
		return &resolved{id: id, name: c.name, source: SourceStatic, uris: c.uris}, nil
	}
	if looksLikeURL(id) {
		if s.cimd == nil {
			return nil, badRequest(CodeInvalidRequest, "unknown client")
		}
		c, err := s.cimd.fetch(ctx, id)
		if err != nil {
			if mp, ok := errors.AsType[*metadataError](err); ok {
				return nil, badRequest(CodeInvalidRequest, "invalid client metadata document: "+mp.reason)
			}
			return nil, badRequest(CodeInvalidRequest, "client metadata document could not be fetched")
		}
		return c, nil
	}
	if s.cfg.dcr && s.fmtClient.Check(id) == nil {
		c, err := s.st.Client(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, badRequest(CodeInvalidRequest, "unknown client")
		}
		if err != nil {
			return nil, internalError("get client", err)
		}
		return &resolved{id: c.ID, name: c.Name, uri: c.URI, source: SourceDynamic, uris: c.RedirectURIs}, nil
	}
	return nil, badRequest(CodeInvalidRequest, "unknown client")
}

// cimdFetcher fetches and validates client ID metadata documents through a
// netpolicy client.
type cimdFetcher struct {
	policy netpolicy.Policy
	client *http.Client
	hosts  []string
}

func newCIMDFetcher(p netpolicy.Policy, hosts []string) *cimdFetcher {
	return &cimdFetcher{policy: p, client: p.Client(metadataTimeout), hosts: hosts}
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
}

// fetch downloads the document at id and validates it. The returned error
// is a *metadataError for a bad document, or a transport error.
func (f *cimdFetcher) fetch(ctx context.Context, id string) (*resolved, error) {
	if err := validMetadataClientID(id); err != nil {
		return nil, problem(CodeInvalidRequest, "%s", err.Error())
	}
	res, err := f.policy.Fetch(ctx, f.client, id, maxMetadataBytes)
	if err != nil {
		return nil, fmt.Errorf("fetch metadata document: %w", err)
	}
	if ct := res.Header.Get("Content-Type"); ct != "" {
		if mt := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0])); mt != "application/json" && !strings.HasSuffix(mt, "+json") {
			return nil, problem(CodeInvalidRequest, "document is not JSON")
		}
	}
	return parseMetadataDocument(id, res.Body, f.hosts)
}

// parseMetadataDocument validates the body of a metadata document fetched
// from id.
func parseMetadataDocument(id string, body []byte, hosts []string) (*resolved, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, problem(CodeInvalidRequest, "document is not a JSON object")
	}
	for k := range raw {
		if strings.HasPrefix(k, "client_secret") || k == "jwks" || k == "jwks_uri" {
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
	name, uris, p := cleanMetadata(doc.ClientName, doc.ClientURI, doc.RedirectURIs, doc.TokenEndpointAuthMethod, doc.GrantTypes, doc.ResponseTypes, hosts)
	if p != nil {
		return nil, p
	}
	return &resolved{id: id, name: name, uri: doc.ClientURI, source: SourceMetadata, uris: uris}, nil
}
