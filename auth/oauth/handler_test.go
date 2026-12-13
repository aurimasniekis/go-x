package oauth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func do(h http.Handler, method, path, contentType, body string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	r.RemoteAddr = testIP + ":5000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func golden(t *testing.T, name string, body []byte) {
	t.Helper()
	var pretty any
	if err := json.Unmarshal(body, &pretty); err != nil {
		t.Fatal(err)
	}
	got, _ := json.MarshalIndent(pretty, "", "  ")
	got = append(got, '\n')
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the golden file (run go test -update):\n%s", name, got)
	}
}

func TestMetadataDocuments(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithAuthorizationEndpoint("https://auth.example.com/authorize"))
	h := e.srv.Handler()

	w := do(h, "GET", "/.well-known/oauth-authorization-server", "", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, type %q", w.Code, w.Header().Get("Content-Type"))
	}
	golden(t, "authorization-server.golden.json", w.Body.Bytes())

	w = do(h, "GET", "/.well-known/oauth-protected-resource/mcp", "", "")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	golden(t, "protected-resource.golden.json", w.Body.Bytes())

	if got := e.srv.ResourceMetadataURL(); got != "https://mcp.example.com/.well-known/oauth-protected-resource/mcp" {
		t.Fatalf("ResourceMetadataURL = %q", got)
	}
	if got := e.srv.Challenge(); got != `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"` {
		t.Fatalf("Challenge = %q", got)
	}
}

func TestMetadataWithoutDCRAndWithIssuerPath(t *testing.T) {
	t.Parallel()
	srv, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer("https://example.com/tenant/a"))
	if err != nil {
		t.Fatal(err)
	}
	m := srv.Metadata()
	if m.RegistrationEndpoint != "" || m.TokenEndpoint != "https://example.com/tenant/a/oauth/token" ||
		m.AuthorizationEndpoint != "https://example.com/tenant/a/oauth/authorize" {
		t.Fatalf("metadata = %+v", m)
	}
	h := srv.Handler()
	if w := do(h, "GET", "/.well-known/oauth-authorization-server/tenant/a", "", ""); w.Code != 200 {
		t.Fatalf("RFC 8414 path insertion not served: %d", w.Code)
	}
	if w := do(h, "POST", "/tenant/a/oauth/register", "application/json", "{}"); w.Code != 404 && w.Code != 405 {
		t.Fatalf("register route exists while DCR is off: %d", w.Code)
	}
	if w := do(h, "POST", "/tenant/a/oauth/token", "application/x-www-form-urlencoded", "grant_type=x&client_id=c"); w.Code != 400 {
		t.Fatalf("token route: %d", w.Code)
	}
	if w := do(h, "GET", "/.well-known/oauth-protected-resource/tenant/a", "", ""); w.Code != 200 {
		t.Fatalf("resource metadata for the issuer-as-resource: %d", w.Code)
	}
}

func TestHTTPFlow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	h := e.srv.Handler()

	w := do(h, "POST", "/oauth/register", "application/json", `{"client_name":"Web","redirect_uris":["`+testRedirect+`"]}`)
	if w.Code != 201 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	var reg oauth.Registration
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil || reg.ClientID == "" {
		t.Fatalf("register body: %v %s", err, w.Body)
	}
	q := e.approve(t, reg.ClientID, testRedirect)

	form := codeForm(reg.ClientID, q.Get("code"), testRedirect, testVerifier).Encode()
	w = do(h, "POST", "/oauth/token", "application/x-www-form-urlencoded; charset=utf-8", form)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("token: %d %v %s", w.Code, w.Header(), w.Body)
	}
	var tok oauth.TokenResponse
	if err := json.Unmarshal(w.Body.Bytes(), &tok); err != nil || tok.AccessToken == "" || tok.RefreshToken == "" {
		t.Fatalf("token body: %v %s", err, w.Body)
	}

	w = do(h, "POST", "/oauth/revoke", "application/x-www-form-urlencoded", url.Values{"client_id": {reg.ClientID}, "token": {tok.RefreshToken}}.Encode())
	if w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); err == nil {
		t.Fatal("token survived revocation over HTTP")
	}
}

func TestHTTPErrors(t *testing.T) {
	t.Parallel()
	e := staticEnv(t)
	h := e.srv.Handler()
	const formType = "application/x-www-form-urlencoded"
	basic := func(id, secret string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id)+":"+url.QueryEscape(secret)))
	}
	tests := []struct {
		name    string
		method  string
		path    string
		ctype   string
		body    string
		hdr     []string
		status  int
		errCode string
		header  [2]string // required response header, if any
	}{
		{"token GET", "GET", "/oauth/token", "", "", nil, 405, "", [2]string{}},
		{"token wrong content type", "POST", "/oauth/token", "application/json", `{}`, nil, 400, "invalid_request", [2]string{}},
		{"token no content type", "POST", "/oauth/token", "", "grant_type=x", nil, 400, "invalid_request", [2]string{}},
		{"token oversized body", "POST", "/oauth/token", formType, "a=" + strings.Repeat("x", 20<<10), nil, 400, "invalid_request", [2]string{}},
		{"token unsupported grant", "POST", "/oauth/token", formType, "grant_type=password&client_id=c", nil, 400, "unsupported_grant_type", [2]string{}},
		{"token malformed form", "POST", "/oauth/token", formType, "a=%zz", nil, 400, "invalid_request", [2]string{}},
		{"token bad basic scheme", "POST", "/oauth/token", formType, "grant_type=x", []string{"Authorization", "Bearer abc"}, 400, "invalid_request", [2]string{}},
		{"token bad basic encoding", "POST", "/oauth/token", formType, "grant_type=x", []string{"Authorization", "Basic !!!"}, 401, "invalid_client", [2]string{"Www-Authenticate", "Basic"}},
		{"token basic without colon", "POST", "/oauth/token", formType, "grant_type=x", []string{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("nocolon"))}, 401, "invalid_client", [2]string{}},
		{"token wrong basic secret", "POST", "/oauth/token", formType, "grant_type=refresh_token&refresh_token=x", []string{"Authorization", basic("ops-console", "bad")}, 401, "invalid_client", [2]string{"Www-Authenticate", "Basic"}},
		{"revoke GET", "GET", "/oauth/revoke", "", "", nil, 405, "", [2]string{}},
		{"revoke no token", "POST", "/oauth/revoke", formType, "client_id=c", nil, 400, "invalid_request", [2]string{}},
		{"register wrong content type", "POST", "/oauth/register", formType, "a=b", nil, 400, "invalid_client_metadata", [2]string{}},
		{"register not json", "POST", "/oauth/register", "application/json", "{", nil, 400, "invalid_client_metadata", [2]string{}},
		{"register trailing data", "POST", "/oauth/register", "application/json", `{"redirect_uris":["https://app.example.org/callback"]} {}`, nil, 400, "invalid_client_metadata", [2]string{}},
		{"register array", "POST", "/oauth/register", "application/json", `[]`, nil, 400, "invalid_client_metadata", [2]string{}},
		{"register wrong type", "POST", "/oauth/register", "application/json", `{"redirect_uris":"x"}`, nil, 400, "invalid_client_metadata", [2]string{}},
		{"register oversized", "POST", "/oauth/register", "application/json", `{"client_name":"` + strings.Repeat("a", 20<<10) + `"}`, nil, 400, "invalid_client_metadata", [2]string{}},
		{"register bad redirect", "POST", "/oauth/register", "application/json", `{"redirect_uris":["javascript:x"]}`, nil, 400, "invalid_redirect_uri", [2]string{}},
		{"register empty", "POST", "/oauth/register", "application/json", `{}`, nil, 400, "invalid_redirect_uri", [2]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := do(h, tt.method, tt.path, tt.ctype, tt.body, tt.hdr...)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d (%s)", w.Code, tt.status, w.Body)
			}
			if tt.errCode != "" {
				var body map[string]string
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["error"] != tt.errCode {
					t.Fatalf("body = %s, want error %s", w.Body, tt.errCode)
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("error response is cacheable")
				}
			}
			if tt.header[0] != "" && !strings.Contains(w.Header().Get(tt.header[0]), tt.header[1]) {
				t.Fatalf("header %s = %q", tt.header[0], w.Header().Get(tt.header[0]))
			}
		})
	}
}

func TestHTTPBasicAuthPercentDecoding(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithStaticClients(oauth.StaticClient{ID: "a b", RedirectURIs: []string{testRedirect}, Secret: "p:w d+-0123456789-abcdefghijklmnopqrstuv"}))
	h := e.srv.Handler()
	// RFC 6749 section 2.3.1: id and secret are form-urlencoded before Base64.
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape("a b")+":"+url.QueryEscape("p:w d+-0123456789-abcdefghijklmnopqrstuv")))
	w := do(h, "POST", "/oauth/token", "application/x-www-form-urlencoded", "grant_type=refresh_token&refresh_token=x", "Authorization", auth)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_grant") {
		t.Fatalf("a correct secret was not accepted: %d %s", w.Code, w.Body)
	}
}

func TestHTTPRateLimitSetsRetryAfter(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithLimits(oauth.Limits{Register: newBucket(0.01, 1)}))
	h := e.srv.Handler()
	body := `{"redirect_uris":["` + testRedirect + `"]}`
	if w := do(h, "POST", "/oauth/register", "application/json", body); w.Code != 201 {
		t.Fatalf("first: %d", w.Code)
	}
	w := do(h, "POST", "/oauth/register", "application/json", body)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("second: %d %v", w.Code, w.Header())
	}
}

func TestHTTPClientIPFunction(t *testing.T) {
	t.Parallel()
	var seen string
	e := newEnv(t, oauth.WithClientIP(func(r *http.Request) string {
		seen = r.Header.Get("X-Real-Ip")
		return seen
	}), oauth.WithAudit(func(_ context.Context, ev oauth.Event) {
		if ev.Type == oauth.EventRejected {
			seen = ev.IP
		}
	}))
	h := e.srv.Handler()
	do(h, "POST", "/oauth/token", "application/x-www-form-urlencoded", "grant_type=password&client_id=c", "X-Real-Ip", "203.0.113.9")
	if seen != "203.0.113.9" {
		t.Fatalf("client address = %q", seen)
	}
}

func TestCORS(t *testing.T) {
	t.Parallel()
	h := newEnv(t).srv.Handler()
	for _, path := range []string{"/oauth/token", "/oauth/register", "/oauth/revoke", "/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp"} {
		w := do(h, "OPTIONS", path, "", "", "Origin", "https://inspector.example", "Access-Control-Request-Method", "POST")
		if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Content-Type") {
			t.Fatalf("%s preflight: %d %v", path, w.Code, w.Header())
		}
	}
	if w := do(h, "GET", "/.well-known/oauth-authorization-server", "", ""); w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("metadata without CORS header")
	}
}
