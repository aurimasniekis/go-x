package oauth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	maxFormBytes = 16 << 10
	// ClientPath endpoints, relative to the issuer URL.
	registerSuffix = "/oauth/register"
	tokenSuffix    = "/oauth/token" //nolint:gosec // endpoint path, not a credential
	revokeSuffix   = "/oauth/revoke"
)

// Metadata is the RFC 8414 authorization server metadata document.
type Metadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint,omitempty"`
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	ScopesSupported                   []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethods     []string `json:"revocation_endpoint_auth_methods_supported"`
	AuthorizationResponseIssParameter bool     `json:"authorization_response_iss_parameter_supported"`
	ClientIDMetadataDocumentSupported bool     `json:"client_id_metadata_document_supported"`
}

// ProtectedResourceMetadata is the RFC 9728 protected resource metadata
// document.
type ProtectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

func (s *Server[S]) base() string { return strings.TrimSuffix(s.issuer.String(), "/") }

func (s *Server[S]) scopeList() []string {
	out := make([]string, 0, len(s.cfg.scopes))
	for _, sc := range s.cfg.scopes {
		out = append(out, sc.Name)
	}
	return out
}

// Metadata returns the authorization server metadata (RFC 8414).
func (s *Server[S]) Metadata() Metadata {
	m := Metadata{
		Issuer:                            s.cfg.issuer,
		AuthorizationEndpoint:             s.cfg.authzEndpoint,
		TokenEndpoint:                     s.base() + tokenSuffix,
		RevocationEndpoint:                s.base() + revokeSuffix,
		ScopesSupported:                   s.scopeList(),
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		AuthorizationResponseIssParameter: true,
		ClientIDMetadataDocumentSupported: s.cimd != nil,
	}
	secrets := s.cfg.confidential || s.cfg.managed
	for _, c := range s.static {
		secrets = secrets || c.secret
	}
	if secrets {
		m.TokenEndpointAuthMethodsSupported = append(m.TokenEndpointAuthMethodsSupported, authSecretBasic, authSecretPost)
	}
	m.RevocationEndpointAuthMethods = m.TokenEndpointAuthMethodsSupported
	if s.cfg.dcr {
		m.RegistrationEndpoint = s.base() + registerSuffix
	}
	return m
}

// ResourceMetadata returns the protected resource metadata (RFC 9728).
func (s *Server[S]) ResourceMetadata() ProtectedResourceMetadata {
	return ProtectedResourceMetadata{
		Resource: s.resource, AuthorizationServers: []string{s.cfg.issuer},
		ScopesSupported: s.scopeList(), BearerMethodsSupported: []string{"header"},
	}
}

// ResourceMetadataURL returns where the protected resource metadata is
// served by [Server.Handler], for the resource_metadata parameter of a
// WWW-Authenticate challenge.
func (s *Server[S]) ResourceMetadataURL() string {
	u, _ := url.Parse(s.resource)
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	return u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + path
}

// Challenge returns the value of the WWW-Authenticate header for a request
// without a valid access token (RFC 9728 section 5.1). Use it with status
// 401.
func (s *Server[S]) Challenge() string {
	return `Bearer resource_metadata="` + s.ResourceMetadataURL() + `"`
}

// Handler returns the HTTP handler of the protocol endpoints that do not
// need a signed-in user:
//
//	GET  /.well-known/oauth-authorization-server[/issuer-path]   RFC 8414
//	GET  /.well-known/oauth-protected-resource[/resource-path]   RFC 9728
//	POST <issuer>/oauth/register                                  RFC 7591, with WithDCR
//	POST <issuer>/oauth/token
//	POST <issuer>/oauth/revoke                                    RFC 7009
//
// Mount it at the root of the host. The authorization endpoint and consent
// page belong to the application: it calls [Server.Authorize],
// [Server.Request] and [Server.Decide]. The handler sets CORS headers for
// browser-based clients, no-store caching on every response and limits
// request bodies to 16 KiB. It is safe for concurrent use.
func (s *Server[S]) Handler() http.Handler {
	mux := http.NewServeMux()
	issuerPath := strings.TrimSuffix(s.issuer.EscapedPath(), "/")
	resPath := ""
	if u, err := url.Parse(s.resource); err == nil {
		resPath = strings.TrimSuffix(u.EscapedPath(), "/")
	}
	handle := func(method, path string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+path, h)
		mux.HandleFunc("OPTIONS "+path, func(w http.ResponseWriter, _ *http.Request) {
			setCORS(w, method)
			w.WriteHeader(http.StatusNoContent)
		})
	}
	handle("GET", "/.well-known/oauth-authorization-server"+issuerPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Metadata())
	})
	handle("GET", "/.well-known/oauth-protected-resource"+resPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.ResourceMetadata())
	})
	if s.cfg.dcr {
		handle("POST", issuerPath+registerSuffix, s.serveRegister)
	}
	handle("POST", issuerPath+tokenSuffix, s.serveToken)
	handle("POST", issuerPath+revokeSuffix, s.serveRevoke)
	return mux
}

func setCORS(w http.ResponseWriter, method string) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", method+", OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	h.Set("Access-Control-Max-Age", "600")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, e *Error, basic bool) {
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", retryAfterSeconds(e.RetryAfter))
	}
	if e.Status == http.StatusUnauthorized && basic {
		w.Header().Set("WWW-Authenticate", `Basic realm="oauth", charset="UTF-8"`)
	}
	body := map[string]string{"error": string(e.Code)}
	if e.Description != "" {
		body["error_description"] = e.Description
	}
	writeJSON(w, e.Status, body)
}

func (s *Server[S]) serveRegister(w http.ResponseWriter, r *http.Request) {
	if ct := mediaType(r); ct != "application/json" {
		writeError(w, badRequest(CodeInvalidClientMetadata, "content type must be application/json"), false)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFormBytes))
	if err != nil {
		writeError(w, badRequest(CodeInvalidClientMetadata, "unreadable or too large request body"), false)
		return
	}
	var in Registration
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&in); err != nil || dec.More() {
		writeError(w, badRequest(CodeInvalidClientMetadata, "body is not a single JSON object of client metadata"), false)
		return
	}
	out, e := s.Register(r.Context(), s.cfg.clientIP(r), in)
	if e != nil {
		s.reportServerError(r.Context(), "register", e)
		writeError(w, e, false)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// reportServerError gives the cause of a server_error answer to
// [WithErrorHook].
func (s *Server[S]) reportServerError(ctx context.Context, op string, e *Error) {
	if e.Code == CodeServerError {
		s.reportError(ctx, op, errors.Unwrap(e))
	}
}

func mediaType(r *http.Request) string {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	return strings.ToLower(strings.TrimSpace(ct))
}

// readForm parses an x-www-form-urlencoded body with a size limit.
func readForm(w http.ResponseWriter, r *http.Request) (url.Values, *ClientAuth, *Error) {
	if mediaType(r) != "application/x-www-form-urlencoded" {
		return nil, nil, badRequest(CodeInvalidRequest, "content type must be application/x-www-form-urlencoded")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFormBytes))
	if err != nil {
		return nil, nil, badRequest(CodeInvalidRequest, "unreadable or too large request body")
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, nil, badRequest(CodeInvalidRequest, "malformed form body")
	}
	var basic *ClientAuth
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, cred, _ := strings.Cut(h, " ")
		if !strings.EqualFold(scheme, "Basic") {
			return nil, nil, badRequest(CodeInvalidRequest, "unsupported Authorization scheme")
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cred))
		if err != nil {
			return nil, nil, newError(CodeInvalidClient, 401, "malformed Basic credentials")
		}
		idEnc, secEnc, ok := strings.Cut(string(raw), ":")
		id, err1 := url.QueryUnescape(idEnc)
		sec, err2 := url.QueryUnescape(secEnc)
		if !ok || err1 != nil || err2 != nil {
			return nil, nil, newError(CodeInvalidClient, 401, "malformed Basic credentials")
		}
		basic = &ClientAuth{ID: id, Secret: sec}
	}
	return form, basic, nil
}

func (s *Server[S]) serveToken(w http.ResponseWriter, r *http.Request) {
	form, basic, e := readForm(w, r)
	if e != nil {
		writeError(w, e, r.Header.Get("Authorization") != "")
		return
	}
	resp, e := s.Token(r.Context(), s.cfg.clientIP(r), form, basic)
	if e != nil {
		s.reportServerError(r.Context(), "token", e)
		writeError(w, e, basic != nil)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server[S]) serveRevoke(w http.ResponseWriter, r *http.Request) {
	form, basic, e := readForm(w, r)
	if e != nil {
		writeError(w, e, r.Header.Get("Authorization") != "")
		return
	}
	if e := s.Revoke(r.Context(), s.cfg.clientIP(r), form, basic); e != nil {
		s.reportServerError(r.Context(), "revoke", e)
		writeError(w, e, basic != nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
}
