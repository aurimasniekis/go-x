package webapi_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// describedAPI mounts every endpoint.
func describedAPI(t *testing.T, opts ...webapi.Option) *webapi.API {
	t.Helper()
	tokens, err := token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), token.NewMemoryStore[webapi.TokenScope]())
	if err != nil {
		t.Fatal(err)
	}
	sso := webapi.WithOIDC(oidc.NewClient(oidc.NewMemoryStore()), webapi.SSOProvider{Provider: oidc.Provider{ID: "idp"}})
	return newAPI(t, webapi.Config{Users: &webapitest.MemoryStore{}, Tokens: tokens}, append(opts, sso)...)
}

func text(v any, keys ...string) string {
	s, _ := get(v, keys...).(string)
	return s
}

func property(d doc, schema, name string) string {
	return text(d, "components", "schemas", schema, "properties", name, "description")
}

// Every operation and property has a description, unless it is listed here
// as saying enough by its name. A new one fails until it gets one or is added.
func TestOpenAPIDescriptionsAreComplete(t *testing.T) {
	t.Parallel()
	d := openAPI(t, describedAPI(t))
	var bare []string
	for _, op := range operations(d, "/auth") {
		if text(op, "description") == "" {
			bare = append(bare, text(op, "operationId"))
		}
	}
	schemas, _ := get(d, "components", "schemas").(map[string]any)
	for name, s := range schemas {
		props, _ := get(s, "properties").(map[string]any)
		for field, p := range props {
			if text(p, "description") == "" {
				bare = append(bare, name+"."+field)
			}
		}
	}
	want := []string{
		"authListSessions", "authLogout", "authLogoutOthers",
		"AuthFieldError.field", "AuthFieldError.message",
		"AuthIdentityInfo.linked_at", "AuthIdentityList.identities",
		"AuthIssuedToken.created_at", "AuthIssuedToken.id", "AuthIssuedToken.name",
		"AuthLoginRequest.password",
		"AuthMe.two_factor_enabled",
		"AuthMe.user",         // nullable $ref
		"AuthConfirmation.me", // $ref: authConfirmTOTP describes it
		"AuthPermission.action", "AuthPermission.object",
		"AuthProblem.detail", "AuthProblem.instance", "AuthProblem.status", "AuthProblem.title", "AuthProblem.type",
		"AuthSessionInfo.id", "AuthSessionInfo.last_seen_at",
		"AuthTokenInfo.created_at", "AuthTokenInfo.id", "AuthTokenInfo.name",
		"AuthUserInfo.id", "AuthUserInfo.username",
	}
	slices.Sort(want)
	slices.Sort(bare)
	if !slices.Equal(bare, want) {
		t.Errorf("without a description:\n got %v\nwant %v", bare, want)
	}
}

// OpenAPI 3.0 ignores what stands next to a $ref.
func TestOpenAPINoDescriptionNextToRef(t *testing.T) {
	t.Parallel()
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if v["description"] != nil && (v["$ref"] != nil || v["anyOf"] != nil) {
				t.Errorf("description next to a reference: %v", v)
			}
			if s, ok := v["description"].(string); ok && strings.ContainsAny(s, "{}[]") {
				t.Errorf("unfinished text: %q", s)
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
	walk(openAPI(t, describedAPI(t, webapi.WithSSOFlowParam(true))))
}

func TestOpenAPIDescriptionFacts(t *testing.T) {
	t.Parallel()
	d := openAPI(t, describedAPI(t))
	ops := operations(d, "/auth")
	properties := map[string][]string{
		"AuthIssueTokenRequest.expires_in":           {"seconds", "or 0 means 2592000.", "At most 31536000."},
		"AuthIssueTokenRequest.permissions":          {"empty: all the caller holds when the token is issued", "capped by what the caller holds"},
		"AuthIssuedToken.token":                      {"this response only"},
		"AuthConfirmation.recovery_codes":            {"this response only"},
		"AuthChangePasswordRequest.current_password": {"leaves it out", "recent sign-in"},
	}
	for field, parts := range properties {
		schema, name, _ := strings.Cut(field, ".")
		for _, part := range parts {
			if got := property(d, schema, name); !strings.Contains(got, part) {
				t.Errorf("%s: %q does not say %q", field, got, part)
			}
		}
	}
	operationTexts := map[string][]string{
		"POST /password":            {"ends the other sessions", "reauth_required or mfa_required"},
		"POST /2fa/enroll":          {"reauth_required"},
		"POST /2fa/confirm":         {"reauth_required"},
		"POST /2fa/disable":         {"reauth_required or mfa_required"},
		"POST /2fa/recovery-codes":  {"reauth_required or mfa_required", "old ones, used or not, stop working"},
		"POST /tokens":              {"reauth_required or mfa_required"},
		"DELETE /identities/{id}":   {"reauth_required or mfa_required"},
		"POST /sso/{provider}/link": {"reauth_required or mfa_required", "A JSON call", "authorization URL"},
		"GET /sso/{provider}/start": {"not a call for fetch", "sso_error=rate_limited", "sso_error=unavailable", "problem JSON: not_found"},
		"GET /sso/{provider}/callback": {
			"not a call for fetch", "failure path", "failed", "denied", "unavailable", "not_allowed", "linked_elsewhere",
			"there is no account that may sign in with the identity",
		},
	}
	for route, parts := range operationTexts {
		for _, part := range parts {
			if got := text(ops[route], "description"); !strings.Contains(got, part) {
				t.Errorf("%s: %q does not say %q", route, got, part)
			}
		}
	}
}

func TestOpenAPITokenLifetimes(t *testing.T) {
	t.Parallel()
	d := openAPI(t, describedAPI(t, webapi.WithTokenTTL(2*time.Hour, 48*time.Hour)))
	got := property(d, "AuthIssueTokenRequest", "expires_in")
	for _, part := range []string{"or 0 means 7200.", "At most 172800."} {
		if !strings.Contains(got, part) {
			t.Errorf("%q does not say %q", got, part)
		}
	}
}

func TestOpenAPISSOFlowParam(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(strconv.FormatBool(on), func(t *testing.T) {
			t.Parallel()
			api := describedAPI(t, webapi.WithSSOFlowParam(on))
			raw, err := api.OpenAPI()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(raw), "sso_flow"); got != on {
				t.Errorf("sso_flow described: %v, want %v", got, on)
			}
			if !on {
				return
			}
			ops := operations(openAPI(t, api), "/auth")
			for route, values := range map[string]string{
				"GET /sso/{provider}/start":    "The failure redirect also carries sso_flow=login or reauth.",
				"GET /sso/{provider}/callback": "The failure redirect also carries sso_flow=login, link or reauth.",
				"POST /sso/{provider}/link":    "The failure redirect also carries sso_flow=link.",
			} {
				if got := text(ops[route], "description"); !strings.Contains(got, values) {
					t.Errorf("%s: %q does not say %q", route, got, values)
				}
			}
		})
	}
}

// The document of a full instance lists 404 for the operations that another
// instance may not mount, and such an instance answers it.
func TestOpenAPIUnmountedOperations(t *testing.T) {
	t.Parallel()
	ops := operations(openAPI(t, describedAPI(t)), "/auth")
	bare := newAPI(t, webapi.Config{Users: &webapitest.MemoryStore{}})
	mounted := operations(openAPI(t, bare), "/auth")
	var unmounted []string
	for _, route := range slices.Sorted(maps.Keys(ops)) {
		if mounted[route] != nil {
			continue
		}
		unmounted = append(unmounted, route)
		if get(ops[route], "responses", "404") == nil {
			t.Errorf("%s: no 404", route)
		}
		if got := text(ops[route], "description"); !strings.Contains(got, "not_found") || !strings.Contains(got, "on a server without") {
			t.Errorf("%s: %q does not say when it answers not_found", route, got)
		}
		method, path, _ := strings.Cut(route, " ")
		req := httptest.NewRequestWithContext(t.Context(), method, "/auth"+strings.NewReplacer("{id}", "x", "{provider}", "idp").Replace(path), http.NoBody)
		req.Header.Set("Origin", "http://app.example")
		rec := httptest.NewRecorder()
		bare.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != apperr.ProblemMediaType ||
			!strings.Contains(rec.Body.String(), `"code":"not_found"`) {
			t.Errorf("%s: %d %s %s", route, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	if want := len(tokenRoutes) + len(linkRoutes); len(unmounted) != want {
		t.Errorf("unmounted %v, want %d", unmounted, want)
	}
}
