package oauth_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

func TestFlowEndToEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	clientID := e.register(t)

	handle, oerr := e.srv.Authorize(ctx, testIP, e.params(clientID, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	if !strings.HasPrefix(handle, "oauth_rq_") {
		t.Fatalf("handle %q has the wrong format", handle)
	}
	req, err := e.srv.Request(ctx, handle)
	if err != nil {
		t.Fatal(err)
	}
	if req.ClientName != "Test client" || req.ClientSource != oauth.SourceDynamic || req.RedirectURI != testRedirect ||
		req.Resource != testResource || len(req.Scopes) != 2 || req.Scopes[0].Description != "Read data" {
		t.Fatalf("unexpected request: %+v", req)
	}
	loc, err := e.srv.Decide(ctx, handle, "user-1", true, grantPayload{Project: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(loc)
	q := u.Query()
	if got := u.Scheme + "://" + u.Host + u.Path; got != testRedirect {
		t.Fatalf("redirect to %q", got)
	}
	if q.Get("state") != "xyz" || q.Get("iss") != testIssuer || !strings.HasPrefix(q.Get("code"), "oauth_ac_") {
		t.Fatalf("redirect query = %v", q)
	}
	if _, err := e.srv.Request(ctx, handle); !errors.Is(err, oauth.ErrUnknownRequest) {
		t.Fatalf("a decided request must be gone, got %v", err)
	}

	tok, oerr := e.srv.Token(ctx, testIP, codeForm(clientID, q.Get("code"), testRedirect, testVerifier), nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	if tok.TokenType != "Bearer" || tok.ExpiresIn != 3600 || tok.Scope != "read write" ||
		!strings.HasPrefix(tok.AccessToken, "oauth_at_") || !strings.HasPrefix(tok.RefreshToken, "oauth_rt_") {
		t.Fatalf("unexpected token response: %+v", tok)
	}
	g, err := e.srv.Authenticate(ctx, tok.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if g.UserID != "user-1" || g.ClientID != clientID || g.Scope.Project != "p1" || g.Resource != testResource {
		t.Fatalf("unexpected grant: %+v", g)
	}

	// Refresh rotates.
	e.clock.Advance(10 * time.Minute)
	tok2, oerr := e.srv.Token(ctx, testIP, refreshForm(clientID, tok.RefreshToken), nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	if tok2.AccessToken == tok.AccessToken || tok2.RefreshToken == tok.RefreshToken {
		t.Fatal("refresh did not rotate the tokens")
	}
	if _, err := e.srv.Authenticate(ctx, tok2.AccessToken); err != nil {
		t.Fatal(err)
	}

	// Reuse of the rotated refresh token revokes the whole grant.
	if _, oerr := e.srv.Token(ctx, testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("reuse: %v", oerr)
	}
	if !e.events.has(oauth.EventReuseDetected, "refresh") {
		t.Fatal("no reuse audit event")
	}
	for name, raw := range map[string]string{"new access": tok2.AccessToken, "old access": tok.AccessToken} {
		if _, err := e.srv.Authenticate(ctx, raw); !errors.Is(err, oauth.ErrInvalidToken) {
			t.Fatalf("%s token still works after reuse: %v", name, err)
		}
	}
	if _, oerr := e.srv.Token(ctx, testIP, refreshForm(clientID, tok2.RefreshToken), nil); oerr == nil {
		t.Fatal("the newest refresh token survived the revocation")
	}
}

func TestDecideDeny(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(clientID, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	loc, err := e.srv.Decide(t.Context(), handle, "user-1", false, grantPayload{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(loc)
	q := u.Query()
	if q.Get("error") != "access_denied" || q.Get("state") != "xyz" || q.Get("iss") != testIssuer || q.Get("code") != "" {
		t.Fatalf("deny redirect = %s", loc)
	}
	if gs, _ := e.srv.Grants(t.Context(), "user-1"); len(gs) != 0 {
		t.Fatalf("deny created grants: %v", gs)
	}
}

func TestDecideRejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	clientID := e.register(t)
	handle, _ := e.srv.Authorize(ctx, testIP, e.params(clientID, testRedirect))

	tests := []struct {
		name   string
		handle string
		user   string
		want   error
	}{
		{"empty handle", "", "u", oauth.ErrUnknownRequest},
		{"garbage handle", "nope", "u", oauth.ErrUnknownRequest},
		{"well-formed unknown handle", "oauth_rq_" + strings.Repeat("A", 43), "u", oauth.ErrUnknownRequest},
		{"access token as handle", "oauth_at_" + strings.Repeat("A", 43), "u", oauth.ErrUnknownRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := e.srv.Decide(ctx, tt.handle, tt.user, true, grantPayload{}); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if _, err := e.srv.Request(ctx, tt.handle); !errors.Is(err, tt.want) {
				t.Fatalf("Request err = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := e.srv.Decide(ctx, handle, "", true, grantPayload{}); err == nil {
		t.Fatal("Decide without a user succeeded")
	}
	// The failed call must not have consumed the request.
	if _, err := e.srv.Request(ctx, handle); err != nil {
		t.Fatalf("request consumed by a rejected decide: %v", err)
	}
	// Decide twice: the second loses.
	if _, err := e.srv.Decide(ctx, handle, "u", true, grantPayload{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.Decide(ctx, handle, "u", true, grantPayload{}); !errors.Is(err, oauth.ErrUnknownRequest) {
		t.Fatalf("second decide: %v", err)
	}
	// Expiry.
	handle, _ = e.srv.Authorize(ctx, testIP, e.params(clientID, testRedirect))
	e.clock.Advance(oauth.DefaultRequestTTL)
	if _, err := e.srv.Decide(ctx, handle, "u", true, grantPayload{}); !errors.Is(err, oauth.ErrUnknownRequest) {
		t.Fatalf("expired request: %v", err)
	}
}

func TestAuthorizeRejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	ok := e.params(clientID, testRedirect)
	mod := func(f func(p *oauth.AuthorizeParams)) oauth.AuthorizeParams {
		p := ok
		f(&p)
		return p
	}
	tests := []struct {
		name     string
		p        oauth.AuthorizeParams
		code     oauth.ErrorCode
		redirect bool // error goes back to the client
	}{
		{"no client", mod(func(p *oauth.AuthorizeParams) { p.ClientID = "" }), oauth.CodeInvalidRequest, false},
		{"unknown client", mod(func(p *oauth.AuthorizeParams) { p.ClientID = "oauth_cl_" + strings.Repeat("A", 43) }), oauth.CodeInvalidRequest, false},
		{"malformed client", mod(func(p *oauth.AuthorizeParams) { p.ClientID = "x" }), oauth.CodeInvalidRequest, false},
		{"huge client", mod(func(p *oauth.AuthorizeParams) { p.ClientID = strings.Repeat("a", 5000) }), oauth.CodeInvalidRequest, false},
		{"no redirect", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = "" }), oauth.CodeInvalidRequest, false},
		{"other redirect", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = "https://evil.example/callback" }), oauth.CodeInvalidRequest, false},
		{"prefix of redirect", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = testRedirect + "/x" }), oauth.CodeInvalidRequest, false},
		{"redirect with query", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = testRedirect + "?a=b" }), oauth.CodeInvalidRequest, false},
		{"redirect case", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = "https://APP.example.org/callback" }), oauth.CodeInvalidRequest, false},
		{"redirect fragment", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = testRedirect + "#x" }), oauth.CodeInvalidRequest, false},
		{"non-loopback port", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = "https://app.example.org:8443/callback" }), oauth.CodeInvalidRequest, false},
		{"loopback other path", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = "http://127.0.0.1:9/other" }), oauth.CodeInvalidRequest, false},
		{"loopback other host", mod(func(p *oauth.AuthorizeParams) { p.RedirectURI = "http://localhost:9/cb" }), oauth.CodeInvalidRequest, false},
		{"state too long", mod(func(p *oauth.AuthorizeParams) { p.State = strings.Repeat("s", 5000) }), oauth.CodeInvalidRequest, false},
		{"token response", mod(func(p *oauth.AuthorizeParams) { p.ResponseType = "token" }), oauth.CodeUnsupportedResponseType, true},
		{"no response type", mod(func(p *oauth.AuthorizeParams) { p.ResponseType = "" }), oauth.CodeUnsupportedResponseType, true},
		{"no challenge", mod(func(p *oauth.AuthorizeParams) { p.CodeChallenge = "" }), oauth.CodeInvalidRequest, true},
		{"plain method", mod(func(p *oauth.AuthorizeParams) { p.CodeChallengeMethod = "plain" }), oauth.CodeInvalidRequest, true},
		{"no method", mod(func(p *oauth.AuthorizeParams) { p.CodeChallengeMethod = "" }), oauth.CodeInvalidRequest, true},
		{"lowercase method", mod(func(p *oauth.AuthorizeParams) { p.CodeChallengeMethod = "s256" }), oauth.CodeInvalidRequest, true},
		{"short challenge", mod(func(p *oauth.AuthorizeParams) { p.CodeChallenge = "abc" }), oauth.CodeInvalidRequest, true},
		{"challenge charset", mod(func(p *oauth.AuthorizeParams) { p.CodeChallenge = strings.Repeat("+", 43) }), oauth.CodeInvalidRequest, true},
		{"unknown scope", mod(func(p *oauth.AuthorizeParams) { p.Scope = "read admin" }), oauth.CodeInvalidScope, true},
		{"huge scope", mod(func(p *oauth.AuthorizeParams) { p.Scope = strings.Repeat("read ", 1000) }), oauth.CodeInvalidScope, true},
		{"other resource", mod(func(p *oauth.AuthorizeParams) { p.Resources = []string{"https://other.example.com/mcp"} }), oauth.CodeInvalidTarget, true},
		{"relative resource", mod(func(p *oauth.AuthorizeParams) { p.Resources = []string{"/mcp"} }), oauth.CodeInvalidTarget, true},
		{"two resources", mod(func(p *oauth.AuthorizeParams) { p.Resources = []string{testResource, "https://other.example.com"} }), oauth.CodeInvalidTarget, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			handle, oerr := e.srv.Authorize(t.Context(), testIP, tt.p)
			if oerr == nil {
				t.Fatalf("accepted, handle %q", handle)
			}
			if handle != "" {
				t.Fatal("handle returned with an error")
			}
			if oerr.Code != tt.code {
				t.Fatalf("code = %s, want %s (%v)", oerr.Code, tt.code, oerr)
			}
			if oerr.Status != 400 {
				t.Fatalf("status = %d", oerr.Status)
			}
			loc := oerr.RedirectURL()
			if tt.redirect != (loc != "") {
				t.Fatalf("RedirectURL = %q, want redirect=%v", loc, tt.redirect)
			}
			if loc != "" {
				u, _ := url.Parse(loc)
				q := u.Query()
				if q.Get("error") != string(tt.code) || q.Get("iss") != testIssuer || !strings.HasPrefix(loc, testRedirect+"?") {
					t.Fatalf("bad error redirect %q", loc)
				}
				if tt.p.State == "xyz" && q.Get("state") != "xyz" {
					t.Fatalf("state missing from %q", loc)
				}
			}
		})
	}
}

func TestAuthorizeDefaultsResourceAndAllowsNoScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	p := e.params(clientID, testRedirect)
	p.Resources, p.Scope = nil, ""
	handle, oerr := e.srv.Authorize(t.Context(), testIP, p)
	if oerr != nil {
		t.Fatal(oerr)
	}
	req, _ := e.srv.Request(t.Context(), handle)
	if req.Resource != testResource || len(req.Scopes) != 0 {
		t.Fatalf("request = %+v", req)
	}
	// Resource compared canonically.
	p.Resources = []string{"HTTPS://MCP.example.com:443/mcp"}
	if _, oerr := e.srv.Authorize(t.Context(), testIP, p); oerr != nil {
		t.Fatalf("canonical resource refused: %v", oerr)
	}
}

func TestLoopbackPortIgnored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t) // registered http://127.0.0.1/cb
	for _, port := range []string{"1", "49152", "65535"} {
		redirect := "http://127.0.0.1:" + port + "/cb"
		q := e.approve(t, clientID, redirect)
		tok, oerr := e.srv.Token(t.Context(), testIP, codeForm(clientID, q.Get("code"), redirect, testVerifier), nil)
		if oerr != nil || tok == nil {
			t.Fatalf("port %s: %v", port, oerr)
		}
	}
}

func TestAuthorizeFromQuery(t *testing.T) {
	t.Parallel()
	q := url.Values{
		"response_type": {"code"}, "client_id": {"c"}, "redirect_uri": {"r"}, "scope": {"read"}, "state": {"s"},
		"code_challenge": {"cc"}, "code_challenge_method": {"S256"}, "resource": {"a", "b"},
	}
	p := oauth.AuthorizeParamsFromQuery(q)
	if p.ResponseType != "code" || p.ClientID != "c" || p.RedirectURI != "r" || p.Scope != "read" || p.State != "s" ||
		p.CodeChallenge != "cc" || p.CodeChallengeMethod != "S256" || len(p.Resources) != 2 {
		t.Fatalf("params = %+v", p)
	}
}
