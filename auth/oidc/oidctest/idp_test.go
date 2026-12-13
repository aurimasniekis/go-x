package oidctest_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
)

const redirect = "https://app.example/callback"

func TestMemoryStoreConformance(t *testing.T) {
	t.Parallel()
	oidctest.RunStateStore(t, func(*testing.T) oidc.StateStore { return oidc.NewMemoryStore() })
}

func newClient(idp *oidctest.IDP, opts ...oidc.Option) *oidc.Client {
	all := append([]oidc.Option{
		oidc.WithRedirectURI(redirect),
		oidc.WithNetPolicy(idp.NetPolicy()),
	}, opts...)
	return oidc.NewClient(oidc.NewMemoryStore(), all...)
}

func get(t *testing.T, u string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	buf := new(strings.Builder)
	b := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(b)
		buf.Write(b[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, []byte(buf.String())
}

func TestDiscoveryAndJWKS(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t, oidctest.WithClient("cid", "sec"))
	if idp.ClientID() != "cid" || idp.ClientSecret() != "sec" {
		t.Fatalf("client = %q/%q", idp.ClientID(), idp.ClientSecret())
	}
	status, body := get(t, idp.Issuer()+"/.well-known/openid-configuration")
	var doc map[string]any
	if status != 200 || json.Unmarshal(body, &doc) != nil || doc["issuer"] != idp.Issuer() {
		t.Fatalf("discovery = %d %s", status, body)
	}
	idp.ModifyDiscovery(func(d map[string]any) { d["issuer"] = "https://other.example" })
	_, body = get(t, idp.Issuer()+"/.well-known/openid-configuration")
	if !strings.Contains(string(body), "other.example") {
		t.Errorf("ModifyDiscovery had no effect: %s", body)
	}
	idp.ModifyDiscovery(nil)

	type jwks struct{ Keys []map[string]any }
	keys := func() []map[string]any {
		var s jwks
		_, b := get(t, idp.Issuer()+"/jwks")
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		return s.Keys
	}
	if got := len(keys()); got != 1 {
		t.Fatalf("keys = %d, want 1", got)
	}
	idp.RotateKey(false)
	if got := len(keys()); got != 2 {
		t.Fatalf("after rotate keys = %d, want 2", got)
	}
	idp.RotateKey(true)
	ks := keys()
	if len(ks) != 2 {
		t.Fatalf("after retiring rotate keys = %d, want 2", len(ks))
	}
	idp.HideKeyID(true)
	for _, k := range keys() {
		if k["kid"] != nil && k["kid"] != "" {
			t.Errorf("kid published while hidden: %v", k["kid"])
		}
	}
	idp.HideKeyID(false)
	idp.UnpublishKeys()
	if got := len(keys()); got != 0 {
		t.Errorf("after unpublish keys = %d, want 0", got)
	}
	if h := idp.Hits(); h.Discovery != 2 || h.JWKS != 5 {
		t.Errorf("hits = %+v", h)
	}
	if status, _ := get(t, idp.Issuer()+"/logout"); status != 200 {
		t.Errorf("logout status = %d", status)
	}
}

func TestFullFlowAlgorithms(t *testing.T) {
	t.Parallel()
	for _, alg := range []string{"RS256", "ES256", "EdDSA"} {
		t.Run(alg, func(t *testing.T) {
			t.Parallel()
			idp := oidctest.New(t)
			idp.SetSigningAlg(alg)
			idp.SetSigningAlg(alg) // already present: no second key
			c := newClient(idp)
			p := idp.Provider("p")
			start, err := c.Start(t.Context(), p, oidc.StartInput{Purpose: "login"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.Callback(t.Context(), p, idp.Follow(t.Context(), start))
			if err != nil {
				t.Fatalf("Callback: %v", err)
			}
			if res.Claims.Subject != "user-1" || res.Claims.Email != "user@example.com" {
				t.Errorf("claims = %+v", res.Claims)
			}
			if q := idp.LastAuthRequest(); q.Get("code_challenge_method") != "S256" {
				t.Errorf("auth request = %v", q)
			}
			if h := idp.Hits(); h.Authorize != 1 || h.Token != 1 {
				t.Errorf("hits = %+v", h)
			}
		})
	}
}

func TestRotationAndKnobs(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		setup   func(*oidctest.IDP)
		wantErr error
	}{
		{"rotate keeps old", func(i *oidctest.IDP) { i.RotateKey(false) }, nil},
		{"rotate retires old", func(i *oidctest.IDP) { i.RotateKey(true) }, nil},
		{"hidden kid", func(i *oidctest.IDP) { i.HideKeyID(true) }, nil},
		{"omit kid", func(i *oidctest.IDP) { i.OmitKeyID(true) }, nil},
		{"corrupt signature", func(i *oidctest.IDP) { i.CorruptSignature(true) }, oidc.ErrTokenValidation},
		{"unpublished keys", func(i *oidctest.IDP) { i.UnpublishKeys() }, oidc.ErrTokenValidation},
		{"alg none", func(i *oidctest.IDP) { i.SetSigningAlg("none"); i.RotateKey(false) }, oidc.ErrTokenValidation},
		{"alg HS256", func(i *oidctest.IDP) { i.SetSigningAlg("HS256"); i.RotateKey(false) }, oidc.ErrTokenValidation},
		{"tampered", func(i *oidctest.IDP) { i.TamperToken(func(string) string { return "not.a.jwt" }) }, oidc.ErrTokenValidation},
		{"claims removed", func(i *oidctest.IDP) { i.ModifyClaims(func(m map[string]any) { delete(m, "sub") }) }, oidc.ErrTokenValidation},
		{"token failure", func(i *oidctest.IDP) { i.FailToken(http.StatusBadRequest) }, oidc.ErrTokenValidation},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			idp := oidctest.New(t, oidctest.WithClock(func() time.Time { return now }))
			c := newClient(idp, oidc.WithClock(func() time.Time { return now }))
			tc.setup(idp)
			p := idp.Provider("p")
			start, err := c.Start(t.Context(), p, oidc.StartInput{Purpose: "login"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Callback(t.Context(), p, idp.Follow(t.Context(), start))
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("Callback: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Callback succeeded, want an error")
			}
		})
	}
}

func TestResetClaimsAndMint(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	idp.ModifyClaims(func(m map[string]any) { m["sub"] = "x" })
	idp.ResetClaims()
	tok := idp.Mint(map[string]any{"sub": "abc"})
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token = %q", tok)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !strings.Contains(string(raw), "abc") {
		t.Errorf("payload = %q, %v", raw, err)
	}
	idp.CorruptSignature(true)
	if bad := idp.Mint(map[string]any{"sub": "abc"}); strings.Split(bad, ".")[2] == parts[2] {
		t.Error("corrupt signature equals the good one")
	}
}

func TestIssuerParam(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	idp.SendIssuerParam(true)
	c := newClient(idp)
	p := idp.Provider("p")
	start, err := c.Start(t.Context(), p, oidc.StartInput{Purpose: "login"})
	if err != nil {
		t.Fatal(err)
	}
	in := idp.Follow(t.Context(), start)
	if in.Issuer != idp.Issuer() {
		t.Errorf("issuer param = %q", in.Issuer)
	}
	if _, err := c.Callback(t.Context(), p, in); err != nil {
		t.Errorf("Callback: %v", err)
	}
}

func TestAuthorizeProtocolErrors(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	base := idp.Issuer() + "/authorize"
	q := func(m map[string]string) string {
		v := url.Values{
			"client_id": {idp.ClientID()}, "redirect_uri": {redirect}, "response_type": {"code"},
			"code_challenge_method": {"S256"}, "code_challenge": {"c"}, "state": {"s"}, "nonce": {"n"},
		}
		for k, val := range m {
			if val == "" {
				v.Del(k)
			} else {
				v.Set(k, val)
			}
		}
		return base + "?" + v.Encode()
	}
	// A request without PKCE is redirected back with an error.
	loc := idp.Authorize(t.Context(), q(map[string]string{"code_challenge": ""}))
	if loc.Query().Get("error") != "invalid_request" {
		t.Errorf("location = %v", loc)
	}
	in := idp.Follow(t.Context(), &oidc.StartResult{RedirectURL: q(map[string]string{"nonce": ""}), Binding: "b"})
	if in.Error != "invalid_request" || in.Binding != "b" {
		t.Errorf("input = %+v", in)
	}
	// Unknown clients and bad redirects are rejected, which Authorize reports through the TB.
	for name, u := range map[string]string{
		"client":   q(map[string]string{"client_id": "nope"}),
		"redirect": q(map[string]string{"redirect_uri": "/relative"}),
		"nothing":  "http://127.0.0.1:1/",
	} {
		ft := &fakeTB{}
		func() {
			defer func() { _ = recover() }()
			oidctest.New(ft).Authorize(context.Background(), u)
		}()
		if !ft.failed {
			t.Errorf("%s: Authorize did not fail the test", name)
		}
	}
}

func TestTokenEndpoint(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	post := func(form url.Values, user, pass string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, idp.Issuer()+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if user != "" {
			req.SetBasicAuth(url.QueryEscape(user), url.QueryEscape(pass))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := post(url.Values{"client_id": {"x"}, "client_secret": {"y"}}, "", ""); got != 401 {
		t.Errorf("bad client status = %d", got)
	}
	if got := post(url.Values{"code": {"unknown"}}, idp.ClientID(), idp.ClientSecret()); got != 400 {
		t.Errorf("unknown code status = %d", got)
	}
	if got := post(url.Values{"client_id": {idp.ClientID()}, "client_secret": {idp.ClientSecret()}, "code": {"unknown"}}, "", ""); got != 400 {
		t.Errorf("form auth unknown code status = %d", got)
	}
	idp.FailToken(http.StatusTeapot)
	if got := post(nil, "", ""); got != http.StatusTeapot {
		t.Errorf("FailToken status = %d", got)
	}
}

func TestWrongVerifierRejected(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	loc := idp.Authorize(t.Context(), idp.Issuer()+"/authorize?"+url.Values{
		"client_id": {idp.ClientID()}, "redirect_uri": {redirect}, "response_type": {"code"},
		"code_challenge_method": {"S256"}, "code_challenge": {"challenge"}, "state": {"s"}, "nonce": {"n"},
	}.Encode())
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"redirect_uri": {redirect}, "code_verifier": {"wrong"},
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, idp.Issuer()+"/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(idp.ClientID(), idp.ClientSecret())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

type fakeTB struct {
	failed bool
}

func (f *fakeTB) Fatalf(string, ...any) { f.failed = true; panic("fatal") }
func (f *fakeTB) Cleanup(func())        {}
