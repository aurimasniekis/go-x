package oauth_test

import (
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// fixture is a metadata document of testdata, for the client ID id.
func fixture(t *testing.T, name, id string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "__ID__", id)
}

// Documents in the shape real clients publish: more grant types than the
// server offers, and private_key_jwt next to "none".
func TestMetadataDocumentFixtures(t *testing.T) { //nolint:paralleltest // subtests share a server that caps concurrent fetches
	ms := newMetadataServer(t)
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	tests := []struct{ file, name, redirect string }{
		{"cimd-public-jwt-bearer.json", "Fixture Assistant", "https://assistant.example/api/mcp/auth_callback"},
		{"cimd-private-key-jwt-or-none.json", "Fixture Chat", "https://chat.example/connector_platform_oauth_redirect"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id := ms.URL + "/" + tc.file
			ms.set("/"+tc.file, jsonDoc(fixture(t, tc.file, id)))
			q := e.approve(t, id, tc.redirect)
			resp, oerr := e.srv.Token(t.Context(), testIP, codeForm(id, q.Get("code"), tc.redirect, testVerifier), nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			// Without a secret: the client is public.
			if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(id, resp.RefreshToken), nil); oerr != nil {
				t.Fatal(oerr)
			}
		})
	}
}

func TestMetadataDocumentAuthMethods(t *testing.T) { //nolint:paralleltest // subtests share a server that caps concurrent fetches
	ms := newMetadataServer(t)
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	tests := []struct {
		name, fields string
		ok           bool
	}{
		{"private_key_jwt only", `"token_endpoint_auth_method":"private_key_jwt"`, false},
		{"private_key_jwt only, listed", `"token_endpoint_auth_method":"private_key_jwt","token_endpoint_auth_methods_supported":["private_key_jwt"]`, false},
		{"no method, none unsupported", `"token_endpoint_auth_methods_supported":["private_key_jwt"]`, false},
		{"no method, none supported", `"token_endpoint_auth_methods_supported":["private_key_jwt","none"]`, true},
		{"secret method stays refused", `"token_endpoint_auth_method":"client_secret_basic","token_endpoint_auth_methods_supported":["none"]`, false},
		{"no authorization_code", `"grant_types":["urn:ietf:params:oauth:grant-type:jwt-bearer"]`, false},
		{"refresh_token and unknown only", `"grant_types":["refresh_token","client_credentials"]`, false},
		{"unknown grant ignored", `"grant_types":["client_credentials","authorization_code"]`, true},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := "/" + string(rune('a'+i)) + ".json"
			id := ms.URL + path
			ms.set(path, jsonDoc(`{"client_id":"`+id+`","redirect_uris":["`+testRedirect+`"],`+tc.fields+`}`))
			_, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
			if (oerr == nil) != tc.ok {
				t.Fatalf("Authorize = %v, want ok=%v", oerr, tc.ok)
			}
		})
	}
}
