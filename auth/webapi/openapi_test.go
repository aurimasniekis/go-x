package webapi_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

var (
	baseRoutes = []string{
		"GET /me", "POST /login", "POST /login/2fa", "POST /logout", "POST /logout/others", "POST /reauth",
		"POST /password", "POST /2fa/enroll", "POST /2fa/confirm", "POST /2fa/disable", "POST /2fa/recovery-codes",
		"GET /sessions", "DELETE /sessions/{id}", "GET /sso/{provider}/start", "GET /sso/{provider}/callback",
	}
	tokenRoutes = []string{"POST /tokens", "GET /tokens", "DELETE /tokens/{id}"}
	linkRoutes  = []string{"POST /sso/{provider}/link", "GET /identities", "DELETE /identities/{id}"}
)

type doc = map[string]any

func openAPI(t *testing.T, api *webapi.API) doc {
	t.Helper()
	raw, err := api.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("x-mcp")) || bytes.Contains(raw, []byte(`"example`)) {
		t.Error("the document has MCP extensions or examples")
	}
	var d doc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func get(v any, keys ...string) any {
	for _, k := range keys {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

// operations maps "METHOD /path-without-prefix" to the operation.
func operations(d doc, prefix string) map[string]any {
	out := map[string]any{}
	paths, _ := d["paths"].(map[string]any)
	for p, item := range paths {
		ops, _ := item.(map[string]any)
		for m, op := range ops {
			out[strings.ToUpper(m)+" "+strings.TrimPrefix(p, prefix)] = op
		}
	}
	return out
}

func TestOpenAPIMatchesRoutes(t *testing.T) {
	t.Parallel()
	tokens, err := token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), token.NewMemoryStore[webapi.TokenScope]())
	if err != nil {
		t.Fatal(err)
	}
	sso := webapi.WithOIDC(oidc.NewClient(oidc.NewMemoryStore()), webapi.SSOProvider{Provider: oidc.Provider{ID: "idp"}})
	// noLinker hides the IdentityLinker of the memory store.
	noLinker := struct{ webapi.UserStore }{&webapitest.MemoryStore{}}
	tests := []struct {
		name   string
		users  webapi.UserStore
		tokens *token.Manager[webapi.TokenScope]
		opts   []webapi.Option
		want   [][]string
	}{
		{"minimal", &webapitest.MemoryStore{}, nil, nil, [][]string{baseRoutes}},
		{"tokens", &webapitest.MemoryStore{}, tokens, nil, [][]string{baseRoutes, tokenRoutes}},
		{"sso and linking", &webapitest.MemoryStore{}, nil, []webapi.Option{sso}, [][]string{baseRoutes, linkRoutes}},
		{"sso without linker", noLinker, tokens, []webapi.Option{sso, webapi.WithPrefix("/api/auth")}, [][]string{baseRoutes, tokenRoutes}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := newAPI(t, webapi.Config{Users: tt.users, Tokens: tt.tokens}, tt.opts...)
			ops := operations(openAPI(t, api), api.Prefix())
			want := slices.Sorted(slices.Values(slices.Concat(tt.want...)))
			if got := slices.Sorted(maps.Keys(ops)); !slices.Equal(got, want) {
				t.Errorf("documented %v, want %v", got, want)
			}
			for _, route := range slices.Concat(baseRoutes, tokenRoutes, linkRoutes) {
				method, path, _ := strings.Cut(route, " ")
				path = strings.NewReplacer("{id}", "x", "{provider}", "nope").Replace(path)
				req := httptest.NewRequestWithContext(t.Context(), method, api.Prefix()+path, http.NoBody)
				req.Header.Set("Origin", "http://app.example")
				rec := httptest.NewRecorder()
				api.Handler().ServeHTTP(rec, req)
				mounted := !strings.Contains(rec.Body.String(), "no such endpoint")
				if documented := ops[route] != nil; mounted != documented {
					t.Errorf("%s: mounted %v, documented %v (%d %s)", route, mounted, documented, rec.Code, rec.Body)
				}
			}
		})
	}
}

// newAPI builds an API with fresh collaborators for what cfg leaves empty.
func newAPI(t *testing.T, cfg webapi.Config, opts ...webapi.Option) *webapi.API {
	t.Helper()
	engine, err := rbac.New(t.Context(), rbac.Policy{}, &grants{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sessions == nil {
		if cfg.Sessions, err = session.NewManager(session.NewMemoryStore()); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.PublicURL == "" {
		cfg.PublicURL = "http://app.example"
	}
	cfg.RBAC, cfg.Domain, cfg.RecoveryKey = engine, "app", bytes.Repeat([]byte("k"), 32)
	api, err := webapi.New(cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func TestOpenAPIDocument(t *testing.T) {
	t.Parallel()
	tokens, err := token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), token.NewMemoryStore[webapi.TokenScope]())
	if err != nil {
		t.Fatal(err)
	}
	api := newAPI(t, webapi.Config{PublicURL: "https://app.example", Users: &webapitest.MemoryStore{}, Tokens: tokens},
		webapi.WithOIDC(oidc.NewClient(oidc.NewMemoryStore()), webapi.SSOProvider{Provider: oidc.Provider{ID: "idp"}}))
	d := openAPI(t, api)
	if d["openapi"] != "3.1.0" {
		t.Errorf("openapi = %v", d["openapi"])
	}
	if got := get(d, "components", "securitySchemes", "AuthSession", "name"); got != "__Host-session" {
		t.Errorf("cookie name = %v", got)
	}
	schemas, _ := get(d, "components", "schemas").(map[string]any)
	for name := range schemas {
		if !strings.HasPrefix(name, "Auth") {
			t.Errorf("schema %q does not start with Auth", name)
		}
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if r, ok := v["$ref"].(string); ok && schemas[strings.TrimPrefix(r, "#/components/schemas/")] == nil {
				t.Errorf("dangling %s", r)
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(d)
	ids := map[any]bool{}
	for route, op := range operations(d, "/auth") {
		id := get(op, "operationId")
		if s, _ := id.(string); !strings.HasPrefix(s, "auth") || ids[id] {
			t.Errorf("%s: operationId %v", route, id)
		}
		ids[id] = true
		params, _ := get(op, "parameters").([]any)
		csrf := slices.ContainsFunc(params, func(p any) bool { return get(p, "name") == "X-CSRF-Token" })
		if csrf == strings.HasPrefix(route, "GET ") {
			t.Errorf("%s: CSRF header = %v", route, csrf)
		}
		for _, status := range []string{"499", "500", "504"} {
			if get(op, "responses", status) == nil {
				t.Errorf("%s: no %s", route, status)
			}
		}
	}
	ops := operations(d, "/auth")
	if get(ops["POST /login"], "responses", "401") == nil || get(ops["POST /login"], "responses", "429", "headers", "Retry-After") == nil {
		t.Errorf("login errors: %v", get(ops["POST /login"], "responses"))
	}
	if get(ops["GET /sso/{provider}/callback"], "responses", "401") != nil {
		t.Error("callback: 401")
	}
	if get(ops["GET /sso/{provider}/start"], "responses", "401") == nil {
		t.Error("start: no 401")
	}
	if get(ops["GET /sso/{provider}/start"], "responses", "303", "headers", "Retry-After") == nil {
		t.Error("start: no Retry-After on the redirect")
	}
}

// validate checks a decoded JSON value against a schema of the document.
func validate(t *testing.T, d doc, at string, schema, v any) {
	t.Helper()
	s, _ := schema.(map[string]any)
	if r, ok := s["$ref"].(string); ok {
		validate(t, d, at, get(d, "components", "schemas", strings.TrimPrefix(r, "#/components/schemas/")), v)
		return
	}
	if alternatives, ok := s["anyOf"].([]any); ok {
		if v != nil {
			validate(t, d, at, alternatives[0], v)
		}
		return
	}
	types, ok := s["type"].([]any)
	if !ok {
		types = []any{s["type"]}
	}
	kind := "null"
	switch v := v.(type) {
	case string:
		kind = "string"
		if s["format"] == "date-time" {
			if _, err := time.Parse(time.RFC3339, v); err != nil {
				t.Errorf("%s: %v", at, err)
			}
		}
	case bool:
		kind = "boolean"
	case float64:
		kind = "integer"
	case []any:
		kind = "array"
		for _, item := range v {
			validate(t, d, at+"[]", s["items"], item)
		}
	case map[string]any:
		kind = "object"
		props, _ := s["properties"].(map[string]any)
		for k, m := range v {
			if props[k] == nil {
				t.Errorf("%s: undocumented member %q", at, k)
				continue
			}
			validate(t, d, at+"."+k, props[k], m)
		}
		required, _ := s["required"].([]any)
		for _, k := range required {
			if name, _ := k.(string); !hasKey(v, name) {
				t.Errorf("%s: required member %q is missing", at, name)
			}
		}
	}
	if !slices.Contains(types, any(kind)) {
		t.Errorf("%s: %s, want %v", at, kind, types)
	}
}

func hasKey(m map[string]any, k string) bool { _, ok := m[k]; return ok }

func decodeSecret(t *testing.T, s string) []byte {
	t.Helper()
	secret, err := otp.DecodeSecret(s)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// Every request type is accepted by its endpoint, and what is sent and
// answered matches the description.
func TestOpenAPIRoundTrip(t *testing.T) {
	t.Parallel()
	se := newSSOEnv(t, nil)
	se.addUser("alice", "member")
	d := openAPI(t, se.api)
	ops := operations(d, "/auth")
	c := se.newClient()
	seen := map[string]bool{}
	call := func(c *client, route, path string, body any) resp {
		t.Helper()
		method, _, _ := strings.Cut(route, " ")
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			validate(t, d, route+" request", get(ops[route], "requestBody", "content", "application/json", "schema"), v)
		}
		r := c.do(method, "/auth"+path, body)
		status := "200"
		switch {
		case r.Status == http.StatusCreated:
			status = "201"
		case r.Status == http.StatusNoContent:
			seen[route] = true
			return r
		case r.Status != http.StatusOK:
			t.Fatalf("%s: %d %s", route, r.Status, r.Raw)
		}
		var v any
		if err := json.Unmarshal(r.Raw, &v); err != nil {
			t.Fatal(err)
		}
		validate(t, d, route, get(ops[route], "responses", status, "content", "application/json", "schema"), v)
		seen[route] = true
		return r
	}

	call(c, "GET /me", "/me", nil)
	call(c, "POST /login", "/login", webapi.LoginRequest{Username: "alice", Password: goodPassword})
	issued := call(c, "POST /tokens", "/tokens", webapi.IssueTokenRequest{Name: "ci", ExpiresIn: 3600})
	call(c, "GET /tokens", "/tokens", nil)
	call(c, "DELETE /tokens/{id}", "/tokens/"+issued.str("id"), nil)
	call(c, "GET /identities", "/identities", nil)
	call(c, "POST /sso/{provider}/link", "/sso/idp/link", webapi.LinkRequest{Next: "/settings"})
	enrolled := call(c, "POST /2fa/enroll", "/2fa/enroll", nil)
	secret := decodeSecret(t, enrolled.str("secret"))
	codes := call(c, "POST /2fa/confirm", "/2fa/confirm", webapi.CodeRequest{Code: se.totpCode(secret, 0)}).list("recovery_codes")
	code := func(i int) string { s, _ := codes[i].(string); return s }
	call(c, "POST /reauth", "/reauth", webapi.ReauthRequest{Password: goodPassword, RecoveryCode: code(0)})

	other := se.newClient()
	call(other, "POST /login", "/login", webapi.LoginRequest{Username: "alice", Password: goodPassword})
	call(other, "POST /login/2fa", "/login/2fa", webapi.SecondFactorRequest{RecoveryCode: code(1)})
	list := call(c, "GET /sessions", "/sessions", nil)
	if len(list.Raw) == 0 {
		t.Fatal("no sessions")
	}
	call(c, "POST /password", "/password", webapi.ChangePasswordRequest{CurrentPassword: goodPassword, NewPassword: goodPassword + " 2"})
	call(c, "POST /logout/others", "/logout/others", nil)
	call(c, "POST /2fa/recovery-codes", "/2fa/recovery-codes", nil)
	call(c, "POST /2fa/disable", "/2fa/disable", nil)
	call(c, "POST /logout", "/logout", nil)

	for route, op := range ops {
		if get(op, "requestBody") != nil && !seen[route] {
			t.Errorf("%s: its request type was not exercised", route)
		}
	}
}
