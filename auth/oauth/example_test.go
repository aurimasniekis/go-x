package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// Project is the application's own payload stored with each grant: here,
// the project the client may reach.
type Project struct{ Name string }

func newExampleServer() *oauth.Server[Project] {
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithResource("https://mcp.example.com/mcp"),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read", Description: "Read project data"}}),
		oauth.WithDCR(0),
	)
	if err != nil {
		panic(err)
	}
	return srv
}

// The whole flow in one process: an MCP client registers, sends the user to
// the authorization endpoint, the user approves on the application's consent
// page, and the client exchanges the code for tokens that the MCP endpoint
// then authenticates.
func Example() {
	ctx := context.Background()
	srv := newExampleServer()
	ip := "192.0.2.10" // the client's address, for rate limiting

	// 1. Dynamic client registration (RFC 7591).
	reg, oerr := srv.Register(ctx, ip, oauth.Registration{
		ClientName:   "Example Client",
		RedirectURIs: []string{"https://client.example.org/callback"},
	})
	if oerr != nil {
		panic(oerr)
	}

	// 2. The client sends the user to the authorization endpoint with PKCE.
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	handle, oerr := srv.Authorize(ctx, ip, oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: "https://client.example.org/callback",
		Scope: "read", State: "abc", CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]),
		CodeChallengeMethod: "S256", Resources: []string{"https://mcp.example.com/mcp"},
	})
	if oerr != nil {
		panic(oerr) // show oerr to the user, or redirect to oerr.RedirectURL() when it is set
	}

	// 3. The consent page shows the request and records the decision.
	req, _ := srv.Request(ctx, handle)
	fmt.Println("consent for:", req.ClientName, "wants", req.Scopes[0].Name)
	redirect, err := srv.Decide(ctx, handle, "user-42", true, Project{Name: "demo"})
	if err != nil {
		panic(err)
	}
	u, _ := url.Parse(redirect)
	fmt.Println("redirected to:", u.Host+u.Path, "state:", u.Query().Get("state"))

	// 4. The client exchanges the code at the token endpoint.
	tok, oerr := srv.Token(ctx, ip, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {reg.ClientID}, "code": {u.Query().Get("code")},
		"redirect_uri": {"https://client.example.org/callback"}, "code_verifier": {verifier},
	}, nil)
	if oerr != nil {
		panic(oerr)
	}
	fmt.Println("token type:", tok.TokenType, "scope:", tok.Scope)

	// 5. The MCP endpoint authenticates the bearer token.
	grant, err := srv.Authenticate(ctx, tok.AccessToken)
	if err != nil {
		panic(err)
	}
	fmt.Println("user:", grant.UserID, "project:", grant.Scope.Name)
	// Output:
	// consent for: Example Client wants read
	// redirected to: client.example.org/callback state: abc
	// token type: Bearer scope: read
	// user: user-42 project: demo
}

// Handler serves the metadata documents, which MCP clients fetch to discover
// the endpoints, and the token, revocation and registration endpoints.
func ExampleServer_Handler() {
	srv := newExampleServer()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	var body struct {
		Issuer               string   `json:"issuer"`
		TokenEndpoint        string   `json:"token_endpoint"`
		RegistrationEndpoint string   `json:"registration_endpoint"`
		CodeChallengeMethods []string `json:"code_challenge_methods_supported"`
	}
	_ = json.NewDecoder(w.Body).Decode(&body)
	fmt.Println(w.Code, body.Issuer)
	fmt.Println(body.TokenEndpoint)
	fmt.Println(body.RegistrationEndpoint)
	fmt.Println(body.CodeChallengeMethods)
	// Output:
	// 200 https://auth.example.com
	// https://auth.example.com/oauth/token
	// https://auth.example.com/oauth/register
	// [S256]
}

// A request to the protected resource without a valid token is answered with
// 401 and a challenge that points the client at the resource metadata.
func ExampleServer_Challenge() {
	srv := newExampleServer()
	fmt.Println(srv.Challenge())
	// Output:
	// Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"
}

// Errors of the authorization request are shown to the user when the client
// or redirect URI is not trusted, and sent back to the client otherwise.
func ExampleError_RedirectURL() {
	ctx := context.Background()
	srv := newExampleServer()
	reg, _ := srv.Register(ctx, "192.0.2.10", oauth.Registration{RedirectURIs: []string{"https://client.example.org/cb"}})

	// An unregistered redirect URI is never redirected to.
	_, oerr := srv.Authorize(ctx, "192.0.2.10", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: "https://evil.example/cb",
	})
	fmt.Printf("%s redirect=%q\n", oerr.Code, oerr.RedirectURL())

	// A bad parameter on a trusted redirect URI is returned to the client.
	_, oerr = srv.Authorize(ctx, "192.0.2.10", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: "https://client.example.org/cb", State: "s1",
		CodeChallenge: strings.Repeat("A", 43), CodeChallengeMethod: "plain",
	})
	u, _ := url.Parse(oerr.RedirectURL())
	fmt.Println(u.Query().Get("error"), u.Query().Get("state"))
	// Output:
	// invalid_request redirect=""
	// invalid_request s1
}

// A client that registers without the refresh_token grant is told so in the
// response, and the server never issues it a refresh token. Registration
// also refuses redirect URIs whose host is not allowed.
func ExampleServer_Register() {
	ctx := context.Background()
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithDCR(0),
		oauth.WithRedirectHosts("*.example.org"),
	)
	if err != nil {
		panic(err)
	}
	reg, oerr := srv.Register(ctx, "192.0.2.10", oauth.Registration{
		ClientName:   "Example Client",
		RedirectURIs: []string{"https://app.example.org/callback"},
		GrantTypes:   []string{"authorization_code"},
	})
	if oerr != nil {
		panic(oerr)
	}
	fmt.Println(reg.GrantTypes)

	_, oerr = srv.Register(ctx, "192.0.2.10", oauth.Registration{RedirectURIs: []string{"https://evil.example.net/callback"}})
	fmt.Println(oerr.Code)
	// Output:
	// [authorization_code]
	// invalid_redirect_uri
}

// A service that can keep a secret registers as a confidential client, which
// the server allows only with WithConfidentialClients. The secret is returned
// once. Rotating it with a grace period lets the service switch over while
// the old secret still works.
func ExampleServer_RotateClientSecret() {
	ctx := context.Background()
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithDCR(0),
		oauth.WithConfidentialClients(),
	)
	if err != nil {
		panic(err)
	}
	reg, oerr := srv.Register(ctx, "192.0.2.10", oauth.Registration{
		RedirectURIs:            []string{"https://client.example.org/callback"},
		TokenEndpointAuthMethod: "client_secret_basic",
	})
	if oerr != nil {
		panic(oerr)
	}
	fmt.Println(reg.TokenEndpointAuthMethod, reg.ClientSecret != "")

	newSecret, err := srv.RotateClientSecret(ctx, reg.ClientID, 24*time.Hour)
	if err != nil {
		panic(err)
	}
	// The token and revocation endpoints accept both until the grace ends.
	for _, secret := range []string{reg.ClientSecret, newSecret, "wrong"} {
		oerr := srv.Revoke(ctx, "192.0.2.10", url.Values{"token": {"some-token"}},
			&oauth.ClientAuth{ID: reg.ClientID, Secret: secret})
		fmt.Println(oerr == nil)
	}
	// Output:
	// client_secret_basic true
	// true
	// true
	// false
}

// Native clients that can only listen on "localhost" need
// WithLocalhostRedirects, off by default (RFC 8252 section 8.3). A registered
// localhost URI then accepts any port.
func ExampleWithLocalhostRedirects() {
	ctx := context.Background()
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithDCR(0),
		oauth.WithLocalhostRedirects(),
	)
	if err != nil {
		panic(err)
	}
	reg, oerr := srv.Register(ctx, "192.0.2.10", oauth.Registration{RedirectURIs: []string{"http://localhost/callback"}})
	if oerr != nil {
		panic(oerr)
	}
	_, oerr = srv.Authorize(ctx, "192.0.2.10", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: "http://localhost:51234/callback",
		CodeChallenge: strings.Repeat("A", 43), CodeChallengeMethod: "S256",
	})
	fmt.Println("accepted:", oerr == nil)
	// Output: accepted: true
}

// Purge removes expired records; run it periodically. It also prunes the
// default client-authentication backoff store.
func ExampleServer_Purge() {
	srv := newExampleServer()
	if err := srv.Purge(context.Background()); err != nil {
		panic(err)
	}
	fmt.Println("purged")
	// Output: purged
}
