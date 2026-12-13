package oauth_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

func staticEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, oauth.WithStaticClients(
		oauth.StaticClient{ID: "ops-console", Name: "Ops console", RedirectURIs: []string{testRedirect}, Secret: "s3cret-value-0123456789-abcdefghijklmnop"},
		oauth.StaticClient{ID: "public-cli", Name: "CLI", RedirectURIs: []string{"http://127.0.0.1/cb"}},
	))
}

func TestStaticConfidentialClient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := staticEnv(t)
	q := e.approve(t, "ops-console", testRedirect)
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {testRedirect}, "code_verifier": {testVerifier},
	}
	req, _ := e.srv.Request(ctx, mustAuthorize(t, e, "ops-console", testRedirect))
	if req.ClientSource != oauth.SourceStatic || req.ClientName != "Ops console" {
		t.Fatalf("request = %+v", req)
	}
	tests := []struct {
		name  string
		form  func() url.Values
		basic *oauth.ClientAuth
		code  oauth.ErrorCode
	}{
		{"no secret", func() url.Values { return with(form, "client_id", "ops-console") }, nil, oauth.CodeInvalidClient},
		{"wrong secret", func() url.Values { return with(form, "client_id", "ops-console", "client_secret", "nope") }, nil, oauth.CodeInvalidClient},
		{"wrong basic secret", func() url.Values { return form }, &oauth.ClientAuth{ID: "ops-console", Secret: "nope"}, oauth.CodeInvalidClient},
		{"both methods", func() url.Values { return with(form, "client_secret", "s3cret-value-0123456789-abcdefghijklmnop") }, &oauth.ClientAuth{ID: "ops-console", Secret: "s3cret-value-0123456789-abcdefghijklmnop"}, oauth.CodeInvalidRequest},
		{"basic and form id differ", func() url.Values { return with(form, "client_id", "public-cli") }, &oauth.ClientAuth{ID: "ops-console", Secret: "s3cret-value-0123456789-abcdefghijklmnop"}, oauth.CodeInvalidRequest},
	}
	for _, tt := range tests {
		if _, oerr := e.srv.Token(ctx, testIP, tt.form(), tt.basic); oerr == nil || oerr.Code != tt.code {
			t.Fatalf("%s: err = %v, want %s", tt.name, oerr, tt.code)
		}
	}
	// A failed attempt consumed the code (it is single use), so start again.
	for name, tc := range map[string]struct {
		form  func(code string) url.Values
		basic *oauth.ClientAuth
	}{
		"basic": {codeFormNoClient, &oauth.ClientAuth{ID: "ops-console", Secret: "s3cret-value-0123456789-abcdefghijklmnop"}},
		"post": {func(code string) url.Values {
			return with(codeFormNoClient(code), "client_id", "ops-console", "client_secret", "s3cret-value-0123456789-abcdefghijklmnop")
		}, nil},
	} {
		e = staticEnv(t)
		q := e.approve(t, "ops-console", testRedirect)
		resp, oerr := e.srv.Token(ctx, "198.51.100.7", tc.form(q.Get("code")), tc.basic)
		if oerr != nil {
			t.Fatalf("%s: %v", name, oerr)
		}
		if _, err := e.srv.Authenticate(ctx, resp.AccessToken); err != nil {
			t.Fatal(err)
		}
	}
}

func codeFormNoClient(code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {testRedirect}, "code_verifier": {testVerifier}}
}

func with(f url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, v := range f {
		out[k] = append([]string(nil), v...)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

func mustAuthorize(t *testing.T, e *env, clientID, redirect string) string {
	t.Helper()
	h, oerr := e.srv.Authorize(t.Context(), testIP, e.params(clientID, redirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	return h
}

func TestStaticClientSecretBackoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := staticEnv(t)
	form := with(refreshForm("ops-console", "oauth_rt_x"), "client_secret", "wrong")
	var throttled *oauth.Error
	for range 8 {
		_, oerr := e.srv.Token(ctx, testIP, form, nil)
		if oerr != nil && oerr.Status == 429 {
			throttled = oerr
			break
		}
	}
	if throttled == nil || throttled.RetryAfter <= 0 {
		t.Fatalf("repeated wrong secrets were not throttled: %v", throttled)
	}
	// Even the right secret is refused while blocked.
	good := with(refreshForm("ops-console", "oauth_rt_x"), "client_secret", "s3cret-value-0123456789-abcdefghijklmnop")
	if _, oerr := e.srv.Token(ctx, testIP, good, nil); oerr == nil || oerr.Status != 429 {
		t.Fatalf("blocked client got through: %v", oerr)
	}
	// Another address is blocked on the client key too (the client is under attack)...
	if _, oerr := e.srv.Token(ctx, "203.0.113.50", good, nil); oerr == nil || oerr.Status != 429 {
		t.Fatalf("client key is not throttled across addresses: %v", oerr)
	}
	// ...until the delay passes.
	e.clock.Advance(throttled.RetryAfter + time.Second)
	if _, oerr := e.srv.Token(ctx, testIP, good, nil); oerr == nil || oerr.Status == 429 {
		t.Fatalf("still throttled after the delay: %v", oerr)
	}
}

func TestStaticPublicClient(t *testing.T) {
	t.Parallel()
	e := staticEnv(t)
	redirect := "http://127.0.0.1:8123/cb"
	q := e.approve(t, "public-cli", redirect)
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm("public-cli", q.Get("code"), redirect, testVerifier), nil); oerr != nil {
		t.Fatal(oerr)
	}
	// Static clients are off unless configured.
	plain := newEnv(t)
	if _, oerr := plain.srv.Authorize(t.Context(), testIP, plain.params("public-cli", redirect)); oerr == nil {
		t.Fatal("static client known without WithStaticClients")
	}
}

func TestStaticClientMetadataAdvertisesSecretMethods(t *testing.T) {
	t.Parallel()
	m := staticEnv(t).srv.Metadata()
	want := []string{"none", "client_secret_basic", "client_secret_post"}
	if len(m.TokenEndpointAuthMethodsSupported) != 3 || m.TokenEndpointAuthMethodsSupported[2] != want[2] {
		t.Fatalf("auth methods = %v", m.TokenEndpointAuthMethodsSupported)
	}
}
