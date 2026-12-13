package oidc_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestLoginRoundTrip(t *testing.T) {
	t.Parallel()
	for _, alg := range []string{"RS256", "ES256", "EdDSA"} {
		t.Run(alg, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.idp.SetSigningAlg(alg)
			e.idp.ModifyClaims(func(c map[string]any) {
				c["groups"] = []any{"admins", "dev"}
				c["amr"] = []any{"pwd"}
			})
			res, err := e.login(t, oidc.StartInput{Purpose: "link", ReturnTo: "/settings?tab=1", UserID: "u1", SessionID: "s1"})
			if err != nil {
				t.Fatalf("login: %v", err)
			}
			if res.Claims.Subject != "user-1" || res.Claims.Email != "user@example.com" || !res.Claims.EmailVerified ||
				res.Claims.Issuer != e.idp.Issuer() || res.Claims.Name != "Test User" {
				t.Errorf("claims = %+v", res.Claims)
			}
			if len(res.Claims.Groups) != 2 || res.Claims.Groups[0] != "admins" {
				t.Errorf("groups = %v", res.Claims.Groups)
			}
			if res.Claims.AuthTime.IsZero() || len(res.Claims.AMR) != 1 {
				t.Errorf("auth_time/amr = %v %v", res.Claims.AuthTime, res.Claims.AMR)
			}
			if res.Purpose != "link" || res.ReturnTo != "/settings?tab=1" || res.UserID != "u1" || res.SessionID != "s1" ||
				res.ProviderID != "idp-1" || res.IDToken == "" || res.Reauth {
				t.Errorf("result = %+v", res)
			}
		})
	}
}

func TestAuthorizationRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.p.ACRValues = []string{"mfa"}
	e.p.Scopes = []string{"groups", "openid"}
	start, err := e.c.Start(t.Context(), e.p, oidc.StartInput{Reauth: true})
	if err != nil {
		t.Fatal(err)
	}
	e.idp.Authorize(t.Context(), start.RedirectURL)
	q := e.idp.LastAuthRequest()
	want := map[string]string{
		"response_type": "code", "client_id": "test-client", "redirect_uri": callbackURI,
		"scope": "openid groups", "code_challenge_method": "S256", "prompt": "login", "max_age": "0", "acr_values": "mfa",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if len(q.Get(k)) < 43 {
			t.Errorf("%s = %q, want at least 43 characters", k, q.Get(k))
		}
	}
	if start.Binding == "" || start.ExpiresAt.Sub(e.clock.Now()) != oidc.DefaultStateTTL {
		t.Errorf("binding %q expires %v", start.Binding, start.ExpiresAt)
	}
	plain := newEnv(t)
	s2, err := plain.c.Start(t.Context(), plain.p, oidc.StartInput{})
	if err != nil {
		t.Fatal(err)
	}
	plain.idp.Authorize(t.Context(), s2.RedirectURL)
	if q := plain.idp.LastAuthRequest(); q.Has("prompt") || q.Has("max_age") || q.Has("acr_values") || q.Get("scope") != "openid email profile" {
		t.Errorf("plain request = %v", q)
	}
}

func TestIDTokenRejections(t *testing.T) {
	t.Parallel()
	now := time.Now()
	tests := []struct {
		name  string
		setup func(e *env)
	}{
		{"wrong issuer", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { c["iss"] = "https://evil.example" }) }},
		{"wrong audience", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { c["aud"] = "other" }) }},
		{"audience list without azp", func(e *env) {
			e.idp.ModifyClaims(func(c map[string]any) { c["aud"] = []any{"test-client", "other"} })
		}},
		{"wrong azp", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { c["azp"] = "other" }) }},
		{"expired", func(e *env) {
			e.idp.ModifyClaims(func(c map[string]any) { c["exp"] = now.Add(-5 * time.Minute).Unix() })
		}},
		{"missing exp", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { delete(c, "exp") }) }},
		{"iat in the future", func(e *env) {
			e.idp.ModifyClaims(func(c map[string]any) { c["iat"] = now.Add(5 * time.Minute).Unix() })
		}},
		{"missing iat", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { delete(c, "iat") }) }},
		{"nbf in the future", func(e *env) {
			e.idp.ModifyClaims(func(c map[string]any) { c["nbf"] = now.Add(5 * time.Minute).Unix() })
		}},
		{"bad nbf type", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { c["nbf"] = "soon" }) }},
		{"wrong nonce", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { c["nonce"] = "other" }) }},
		{"missing nonce", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { delete(c, "nonce") }) }},
		{"missing subject", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { delete(c, "sub") }) }},
		{"wrong at_hash", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { c["at_hash"] = "AAAAAAAAAAAAAAAAAAAAAA" }) }},
		{"alg none", func(e *env) { e.idp.SetSigningAlg("none") }},
		{"alg HS256", func(e *env) { e.idp.SetSigningAlg("HS256") }},
		{"corrupt signature", func(e *env) { e.idp.CorruptSignature(true) }},
		{"unknown key", func(e *env) { e.idp.UnpublishKeys() }},
		{"not a jwt", func(e *env) { e.idp.TamperToken(func(string) string { return "garbage" }) }},
		{"oversized token", func(e *env) { e.idp.TamperToken(func(string) string { return strings.Repeat("a", 70<<10) }) }},
		{"payload not an object", func(e *env) {
			e.idp.TamperToken(func(tok string) string {
				parts := strings.Split(tok, ".")
				return parts[0] + ".WzFd." + parts[2]
			})
		}},
		{"two signatures", func(e *env) {
			e.idp.TamperToken(func(string) string {
				return `{"payload":"e30","signatures":[{"protected":"e30","signature":"AA"},{"protected":"e30","signature":"AA"}]}`
			})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.setup(e)
			_, err := e.login(t, oidc.StartInput{})
			if !errors.Is(err, oidc.ErrTokenValidation) {
				t.Fatalf("error = %v, want ErrTokenValidation", err)
			}
		})
	}
}

func TestSkewAndAlgorithmPolicy(t *testing.T) {
	t.Parallel()
	t.Run("expiry within skew is accepted", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.idp.ModifyClaims(func(c map[string]any) { c["exp"] = time.Now().Add(-10 * time.Second).Unix() })
		if _, err := e.login(t, oidc.StartInput{}); err != nil {
			t.Fatalf("login: %v", err)
		}
	})
	t.Run("skew is capped at 60 seconds", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oidc.WithSkew(time.Hour))
		e.idp.ModifyClaims(func(c map[string]any) { c["exp"] = time.Now().Add(-90 * time.Second).Unix() })
		if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrTokenValidation) {
			t.Fatalf("error = %v, want ErrTokenValidation", err)
		}
	})
	t.Run("allowlist narrows algorithms", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oidc.WithSigningAlgs("RS256", "HS256", "none"))
		e.idp.SetSigningAlg("ES256")
		if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrTokenValidation) {
			t.Fatalf("error = %v, want ErrTokenValidation", err)
		}
	})
	t.Run("token without kid with one key", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.idp.OmitKeyID(true)
		if _, err := e.login(t, oidc.StartInput{}); err != nil {
			t.Fatalf("login: %v", err)
		}
	})
}

func TestKeyRotationAndRefetch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatal(err)
	}
	if h := e.idp.Hits(); h.JWKS != 1 || h.Discovery != 1 {
		t.Fatalf("hits after first login = %+v", h)
	}
	e.idp.RotateKey(false)
	// The unknown key is within the minimum refetch interval: no fetch.
	if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrTokenValidation) {
		t.Fatalf("error = %v, want ErrTokenValidation", err)
	}
	if h := e.idp.Hits(); h.JWKS != 1 {
		t.Errorf("JWKS fetches = %d inside the interval, want 1", h.JWKS)
	}
	e.clock.Advance(11 * time.Second)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatalf("login after interval: %v", err)
	}
	if h := e.idp.Hits(); h.JWKS != 2 || h.Discovery != 1 {
		t.Errorf("hits = %+v, want one refetch and cached discovery", h)
	}
	// A retired old key no longer verifies once the set is refreshed.
	e.idp.RotateKey(true)
	e.clock.Advance(11 * time.Second)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatalf("login with newest key: %v", err)
	}
}

func TestFlowRejections(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tests := []struct {
		name string
		do   func(t *testing.T, e *env) error
		want error
	}{
		{"reused state", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			if _, err := e.c.Callback(ctx, e.p, in); err != nil {
				t.Fatal(err)
			}
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"unknown state", func(t *testing.T, e *env) error {
			t.Helper()
			_, err := e.c.Callback(ctx, e.p, oidc.CallbackInput{State: "nope", Code: "x", Binding: "y"})
			return err
		}, oidc.ErrInvalidState},
		{"empty state", func(t *testing.T, e *env) error {
			t.Helper()
			_, err := e.c.Callback(ctx, e.p, oidc.CallbackInput{})
			return err
		}, oidc.ErrInvalidState},
		{"wrong binding", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			in.Binding = "other"
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"missing binding", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			in.Binding = ""
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"binding failure burns the state", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			bad := in
			bad.Binding = "other"
			_, _ = e.c.Callback(ctx, e.p, bad)
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"expired state", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			e.clock.Advance(oidc.DefaultStateTTL + time.Second)
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"other provider", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			other := e.p
			other.ID = "idp-2"
			_, err := e.c.Callback(ctx, other, in)
			return err
		}, oidc.ErrInvalidState},
		{"issuer parameter mismatch", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			in.Issuer = "https://evil.example"
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"missing code", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			in.Code = ""
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrInvalidState},
		{"oversized input", func(t *testing.T, e *env) error {
			t.Helper()
			_, err := e.c.Callback(ctx, e.p, oidc.CallbackInput{State: strings.Repeat("a", 1000)})
			return err
		}, oidc.ErrInvalidState},
		{"provider error", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			in = oidc.CallbackInput{State: in.State, Binding: in.Binding, Error: "access_denied", ErrorDescription: "no"}
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrAuthorizationFailed},
		{"token endpoint refuses", func(t *testing.T, e *env) error {
			t.Helper()
			e.idp.FailToken(400)
			_, err := e.login(t, oidc.StartInput{})
			return err
		}, oidc.ErrExchangeFailed},
		{"wrong client secret", func(t *testing.T, e *env) error {
			t.Helper()
			e.p.ClientSecret = "wrong"
			_, err := e.login(t, oidc.StartInput{})
			return err
		}, oidc.ErrExchangeFailed},
		{"forged code", func(t *testing.T, e *env) error {
			t.Helper()
			start, _ := e.c.Start(ctx, e.p, oidc.StartInput{})
			in := e.idp.Follow(ctx, start)
			in.Code = "forged"
			_, err := e.c.Callback(ctx, e.p, in)
			return err
		}, oidc.ErrExchangeFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			err := tt.do(t, e)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if strings.Contains(err.Error(), "test-secret") || strings.Contains(err.Error(), "forged") {
				t.Errorf("error leaks input: %v", err)
			}
		})
	}
}

func TestStepUp(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(e *env)
		want  error
	}{
		{"fresh authentication", func(e *env) {}, nil},
		{"missing auth_time", func(e *env) { e.idp.ModifyClaims(func(c map[string]any) { delete(c, "auth_time") }) }, oidc.ErrStepUpFailed},
		{"old auth_time", func(e *env) {
			e.idp.ModifyClaims(func(c map[string]any) { c["auth_time"] = time.Now().Add(-time.Hour).Unix() })
		}, oidc.ErrStepUpFailed},
		{"acr accepted", func(e *env) {
			e.p.ACRValues = []string{"mfa", "hwk"}
			e.idp.ModifyClaims(func(c map[string]any) { c["acr"] = "hwk" })
		}, nil},
		{"acr not requested", func(e *env) {
			e.p.ACRValues = []string{"mfa"}
			e.idp.ModifyClaims(func(c map[string]any) { c["acr"] = "pwd" })
		}, oidc.ErrStepUpFailed},
		{"acr missing", func(e *env) { e.p.ACRValues = []string{"mfa"} }, oidc.ErrStepUpFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.setup(e)
			res, err := e.login(t, oidc.StartInput{Reauth: true, Purpose: "reauth"})
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if err == nil && !res.Reauth {
				t.Error("Result.Reauth = false")
			}
		})
	}
	t.Run("plain login enforces acr but not auth_time", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.p.ACRValues = []string{"mfa"}
		e.idp.ModifyClaims(func(c map[string]any) { delete(c, "auth_time"); c["acr"] = "mfa" })
		if _, err := e.login(t, oidc.StartInput{}); err != nil {
			t.Fatalf("login: %v", err)
		}
	})
	t.Run("plain login rejects a missing or wrong acr", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.p.ACRValues = []string{"mfa"}
		if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrStepUpFailed) {
			t.Fatalf("missing acr: error = %v", err)
		}
		e.idp.ModifyClaims(func(c map[string]any) { c["acr"] = "pwd" })
		if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrStepUpFailed) {
			t.Fatalf("wrong acr: error = %v", err)
		}
	})
}

func TestDiscoveryHardening(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(e *env, opts *[]oidc.Option)
		want  error
		also  error
	}{
		{"issuer mismatch", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) { d["issuer"] = "https://evil.example" })
		}, oidc.ErrProviderUnavailable, nil},
		{"endpoint on another site", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) {
				u, _ := url.Parse(e.idp.Issuer())
				d["token_endpoint"] = "http://localhost:" + u.Port() + "/token"
			})
		}, oidc.ErrProviderUnavailable, nil},
		{"missing endpoint", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) { delete(d, "jwks_uri") })
		}, oidc.ErrProviderUnavailable, nil},
		{"endpoint not a url", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) { d["token_endpoint"] = "http://[::1" })
		}, oidc.ErrProviderUnavailable, nil},
		{"no PKCE S256", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) { d["code_challenge_methods_supported"] = []string{"plain"} })
		}, oidc.ErrProviderUnavailable, nil},
		{"no usable algorithm", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) { d["id_token_signing_alg_values_supported"] = []string{"HS256", "none"} })
		}, oidc.ErrProviderUnavailable, nil},
		{"malformed document", func(e *env, _ *[]oidc.Option) {
			e.idp.ModifyDiscovery(func(d map[string]any) { d["issuer"] = []int{1} })
		}, oidc.ErrProviderUnavailable, nil},
		{"private network blocked by default", func(e *env, o *[]oidc.Option) {
			e.p.AllowPrivateNetwork = false
			*o = append(*o, oidc.WithNetPolicy(netpolicy.Policy{AllowHTTP: func(string) bool { return true }}))
		}, oidc.ErrProviderUnavailable, netpolicy.ErrBlockedAddress},
		{"plain http blocked by default", func(e *env, o *[]oidc.Option) {
			*o = append(*o, oidc.WithNetPolicy(netpolicy.Policy{AllowPrivate: true}))
		}, oidc.ErrProviderUnavailable, netpolicy.ErrScheme},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			var opts []oidc.Option
			tt.setup(e, &opts)
			c := e.c
			if len(opts) > 0 {
				c = oidc.NewClient(oidc.NewMemoryStore(), append([]oidc.Option{oidc.WithRedirectURI(callbackURI)}, opts...)...)
			}
			_, err := c.Start(t.Context(), e.p, oidc.StartInput{})
			if !errors.Is(err, tt.want) || (tt.also != nil && !errors.Is(err, tt.also)) {
				t.Fatalf("error = %v, want %v and %v", err, tt.want, tt.also)
			}
		})
	}
	t.Run("cross-site endpoints can be allowed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.p.AllowCrossSiteEndpoints = true
		e.idp.ModifyDiscovery(func(d map[string]any) {
			u, _ := url.Parse(e.idp.Issuer())
			d["authorization_endpoint"] = "http://localhost:" + u.Port() + "/authorize"
		})
		if _, err := e.c.Start(t.Context(), e.p, oidc.StartInput{}); err != nil {
			t.Fatalf("Start: %v", err)
		}
	})
}

func TestDiscoveryCaching(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 2 {
		if _, err := e.login(t, oidc.StartInput{}); err != nil {
			t.Fatal(err)
		}
	}
	if h := e.idp.Hits(); h.Discovery != 1 {
		t.Fatalf("discovery fetches = %d, want 1", h.Discovery)
	}
	e.c.Forget(e.p.ID)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatal(err)
	}
	if h := e.idp.Hits(); h.Discovery != 2 {
		t.Fatalf("discovery fetches after Forget = %d, want 2", h.Discovery)
	}
	e.p.Version++
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatal(err)
	}
	if h := e.idp.Hits(); h.Discovery != 3 {
		t.Fatalf("discovery fetches after Version change = %d, want 3", h.Discovery)
	}
	e.clock.Advance(2 * time.Hour)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatal(err)
	}
	if h := e.idp.Hits(); h.Discovery != 4 {
		t.Fatalf("discovery fetches after TTL = %d, want 4", h.Discovery)
	}
}

func TestStoredFlowHoldsNoSecrets(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oidc.WithSealer(newSealer(t)), oidc.WithNamespace("app"), oidc.WithDigestKey([]byte("k")))
	start, err := e.c.Start(t.Context(), e.p, oidc.StartInput{ReturnTo: "https://evil.example/"})
	if err != nil {
		t.Fatal(err)
	}
	fs := e.store.put[0]
	q := e.idp.Authorize(t.Context(), start.RedirectURL).Query()
	if len(fs.StateDigest) != 32 || len(fs.NonceDigest) != 32 || len(fs.BindingDigest) != 32 {
		t.Errorf("digest lengths %d %d %d", len(fs.StateDigest), len(fs.NonceDigest), len(fs.BindingDigest))
	}
	for _, secret := range []string{q.Get("state"), start.Binding, e.idp.LastAuthRequest().Get("nonce")} {
		for _, f := range [][]byte{fs.StateDigest, fs.NonceDigest, fs.BindingDigest, fs.Verifier} {
			if strings.Contains(string(f), secret) {
				t.Error("stored record contains a plain secret")
			}
		}
	}
	if len(fs.Verifier) <= 43 {
		t.Errorf("verifier length %d, want sealed (longer than 43)", len(fs.Verifier))
	}
	if fs.ReturnTo != "/" {
		t.Errorf("ReturnTo = %q, want sanitized /", fs.ReturnTo)
	}
	res, err := e.c.Callback(t.Context(), e.p, oidc.CallbackInput{State: q.Get("state"), Code: q.Get("code"), Binding: start.Binding})
	if err != nil || res.Claims.Subject != "user-1" {
		t.Fatalf("Callback: %v", err)
	}
}

func TestNamespaceAndSealerBinding(t *testing.T) {
	t.Parallel()
	sealer := newSealer(t)
	a := newEnv(t, oidc.WithSealer(sealer), oidc.WithNamespace("a"))
	start, err := a.c.Start(t.Context(), a.p, oidc.StartInput{})
	if err != nil {
		t.Fatal(err)
	}
	in := a.idp.Follow(t.Context(), start)
	// Another namespace computes other digests, so the state is unknown to it.
	b := oidc.NewClient(a.store, oidc.WithNamespace("b"), oidc.WithSealer(sealer), oidc.WithNetPolicy(a.idp.NetPolicy()))
	if _, err := b.Callback(t.Context(), a.p, in); !errors.Is(err, oidc.ErrInvalidState) {
		t.Fatalf("other namespace error = %v, want ErrInvalidState", err)
	}
	// A sealer with another key cannot open the verifier.
	start, _ = a.c.Start(t.Context(), a.p, oidc.StartInput{})
	in = a.idp.Follow(t.Context(), start)
	c := oidc.NewClient(a.store, oidc.WithNamespace("a"), oidc.WithSealer(newSealer(t)), oidc.WithNetPolicy(a.idp.NetPolicy()))
	if _, err := c.Callback(t.Context(), a.p, in); !errors.Is(err, oidc.ErrInvalidState) {
		t.Fatalf("wrong sealer error = %v, want ErrInvalidState", err)
	}
}

func TestStartValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name string
		p    func(p *oidc.Provider)
		in   oidc.StartInput
		want error
	}{
		{"bad redirect uri scheme", func(*oidc.Provider) {}, oidc.StartInput{RedirectURI: "ftp://x"}, nil},
		{"empty id", func(p *oidc.Provider) { p.ID = "" }, oidc.StartInput{}, oidc.ErrInvalidProvider},
		{"empty client id", func(p *oidc.Provider) { p.ClientID = "" }, oidc.StartInput{}, oidc.ErrInvalidProvider},
		{"bad issuer", func(p *oidc.Provider) { p.Issuer = "not a url" }, oidc.StartInput{}, oidc.ErrInvalidProvider},
		{"issuer with query", func(p *oidc.Provider) { p.Issuer += "?x=1" }, oidc.StartInput{}, oidc.ErrInvalidProvider},
		{"bad ca bundle", func(p *oidc.Provider) { p.CABundlePEM = "junk" }, oidc.StartInput{}, oidc.ErrInvalidProvider},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := e.p
			tt.p(&p)
			_, err := e.c.Start(t.Context(), p, tt.in)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
	t.Run("redirect uri required", func(t *testing.T) {
		t.Parallel()
		c := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithNetPolicy(e.idp.NetPolicy()))
		if _, err := c.Start(t.Context(), e.p, oidc.StartInput{}); err == nil {
			t.Fatal("Start without redirect URI succeeded")
		}
		if _, err := c.Start(t.Context(), e.p, oidc.StartInput{RedirectURI: "http://example.com/cb"}); err == nil {
			t.Fatal("Start with plain http non-loopback redirect URI succeeded")
		}
		if _, err := c.Start(t.Context(), e.p, oidc.StartInput{RedirectURI: "http://127.0.0.1:8080/cb"}); err != nil {
			t.Fatalf("Start with loopback http redirect URI: %v", err)
		}
	})
}

func TestStateTTLIsCapped(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oidc.WithStateTTL(time.Hour))
	start, err := e.c.Start(t.Context(), e.p, oidc.StartInput{})
	if err != nil {
		t.Fatal(err)
	}
	if got := start.ExpiresAt.Sub(e.clock.Now()); got != oidc.MaxStateTTL {
		t.Errorf("state lifetime = %v, want %v", got, oidc.MaxStateTTL)
	}
}

func TestLogoutURL(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got, err := e.c.LogoutURL(t.Context(), e.p, "tok", "https://app.example/bye")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	q := u.Query()
	if u.Path != "/logout" || q.Get("id_token_hint") != "tok" || q.Get("client_id") != "test-client" ||
		q.Get("post_logout_redirect_uri") != "https://app.example/bye" {
		t.Errorf("logout url = %s", got)
	}
	e.idp.ModifyDiscovery(func(d map[string]any) { delete(d, "end_session_endpoint") })
	e.c.Forget(e.p.ID)
	if _, err := e.c.LogoutURL(t.Context(), e.p, "", ""); !errors.Is(err, oidc.ErrLogoutUnsupported) {
		t.Errorf("error = %v, want ErrLogoutUnsupported", err)
	}
}

func TestSendIssuerParam(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.idp.SendIssuerParam(true)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatalf("login with iss parameter: %v", err)
	}
}

func TestContextCanceled(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	start, err := e.c.Start(t.Context(), e.p, oidc.StartInput{})
	if err != nil {
		t.Fatal(err)
	}
	in := e.idp.Follow(t.Context(), start)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.c.Callback(ctx, e.p, in); err == nil {
		t.Fatal("Callback with canceled context succeeded")
	}
}

func TestConcurrentLogins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 8 {
		t.Run("login", func(t *testing.T) {
			t.Parallel()
			if _, err := e.login(t, oidc.StartInput{}); err != nil {
				t.Errorf("login: %v", err)
			}
		})
	}
}

func TestProviderRedaction(t *testing.T) {
	t.Parallel()
	p := oidc.Provider{ID: "a", Issuer: "https://idp.example", ClientID: "c", ClientSecret: "hunter2-secret"}
	for _, s := range []string{p.String(), p.GoString()} {
		if strings.Contains(s, "hunter2") || !strings.Contains(s, "idp.example") {
			t.Errorf("rendering %q", s)
		}
	}
	if v := p.LogValue().String(); strings.Contains(v, "hunter2") {
		t.Errorf("log value %q leaks the secret", v)
	}
}

func TestIssuerParamRequiredWhenAdvertised(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.idp.ModifyDiscovery(func(d map[string]any) { d["authorization_response_iss_parameter_supported"] = true })
	if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrInvalidState) {
		t.Fatalf("without iss: error = %v, want ErrInvalidState", err)
	}
	e.idp.SendIssuerParam(true)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatalf("with iss: %v", err)
	}
}

func TestNewClientNilStore(t *testing.T) {
	t.Parallel()
	c := oidc.NewClient(nil)
	p := oidc.Provider{ID: "x", Issuer: "https://idp.example.com", ClientID: "c"}
	if _, err := c.Start(t.Context(), p, oidc.StartInput{}); !errors.Is(err, oidc.ErrNoStore) {
		t.Errorf("Start = %v, want ErrNoStore", err)
	}
	if _, err := c.Callback(t.Context(), p, oidc.CallbackInput{State: "s"}); !errors.Is(err, oidc.ErrNoStore) {
		t.Errorf("Callback = %v, want ErrNoStore", err)
	}
	if _, err := c.LogoutURL(t.Context(), p, "", ""); !errors.Is(err, oidc.ErrNoStore) {
		t.Errorf("LogoutURL = %v, want ErrNoStore", err)
	}
}

func TestKeylessKeySetWithOneKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.idp.HideKeyID(true)
	if _, err := e.login(t, oidc.StartInput{}); err != nil {
		t.Fatalf("single key without kid: %v", err)
	}
	e.idp.RotateKey(false) // two keys now: kid-less keys are ambiguous
	e.clock.Advance(time.Minute)
	if _, err := e.login(t, oidc.StartInput{}); !errors.Is(err, oidc.ErrTokenValidation) {
		t.Fatalf("two keys without kid: error = %v, want ErrTokenValidation", err)
	}
}

func TestDiscoveryFailsFastAndIsShared(t *testing.T) {
	t.Parallel()
	t.Run("failure is remembered", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.idp.ModifyDiscovery(func(d map[string]any) { d["issuer"] = "https://other.example" })
		for range 3 {
			if _, err := e.c.Start(t.Context(), e.p, oidc.StartInput{}); !errors.Is(err, oidc.ErrProviderUnavailable) {
				t.Fatalf("Start = %v", err)
			}
		}
		if n := e.idp.Hits().Discovery; n != 1 {
			t.Fatalf("discovery fetched %d times, want 1", n)
		}
		e.idp.ModifyDiscovery(func(d map[string]any) {})
		e.clock.Advance(time.Minute)
		if _, err := e.c.Start(t.Context(), e.p, oidc.StartInput{}); err != nil {
			t.Fatalf("Start after the backoff: %v", err)
		}
	})
	t.Run("concurrent callers share one fetch", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if _, err := e.c.Start(t.Context(), e.p, oidc.StartInput{}); err != nil {
					t.Errorf("Start: %v", err)
				}
			})
		}
		wg.Wait()
		if n := e.idp.Hits().Discovery; n != 1 {
			t.Errorf("discovery fetched %d times, want 1", n)
		}
	})
	t.Run("a waiter can give up", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := e.c.Start(ctx, e.p, oidc.StartInput{}); err == nil {
			t.Fatal("Start with a canceled context succeeded")
		}
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestWithRandomCoversVerifier(t *testing.T) {
	t.Parallel()
	var urls []string
	for range 2 {
		e := newEnv(t, oidc.WithRandom(zeroReader{}))
		start, err := e.c.Start(t.Context(), e.p, oidc.StartInput{})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(start.RedirectURL)
		urls = append(urls, u.Query().Get("code_challenge")+"|"+u.Query().Get("state"))
	}
	if urls[0] != urls[1] || strings.HasPrefix(urls[0], "|") {
		t.Errorf("seeded flows differ: %v", urls)
	}
}

func TestTenantHostedDomainAndRawClaims(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		rules      oidc.JITRules
		wantOK     bool
		wantReason string
	}{
		{"allowed tenant and domain", oidc.JITRules{Tenants: []string{"tenant-1"}, HostedDomains: []string{"example.com"}}, true, ""},
		{"wrong tenant", oidc.JITRules{Tenants: []string{"tenant-2"}}, false, "tenant"},
		{"wrong domain", oidc.JITRules{HostedDomains: []string{"other.example"}}, false, "hosted_domain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.idp.ModifyClaims(func(m map[string]any) {
				m["tid"] = "tenant-1"
				m["hd"] = "example.com"
				m["roles"] = []string{"admin", "dev"}
			})
			res, err := e.login(t, oidc.StartInput{})
			if err != nil {
				t.Fatal(err)
			}
			if res.Claims.Tenant != "tenant-1" || res.Claims.HostedDomain != "example.com" {
				t.Fatalf("claims = tenant %q, hd %q", res.Claims.Tenant, res.Claims.HostedDomain)
			}
			ok, reason := tt.rules.Allow(res.Claims)
			if ok != tt.wantOK || reason != tt.wantReason {
				t.Errorf("Allow = %v, %q; want %v, %q", ok, reason, tt.wantOK, tt.wantReason)
			}
			var roles []string
			if err := res.Claims.Extra("roles", &roles); err != nil || len(roles) != 2 || roles[1] != "dev" {
				t.Errorf("Extra(roles) = %v, %v", roles, err)
			}
		})
	}
}
