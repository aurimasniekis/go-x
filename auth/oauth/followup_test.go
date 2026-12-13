package oauth_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/token"
)

// Regression tests for the post-merge review of auth/oauth.

func TestRedirectHostsRefuseNonASCIIHosts(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithRedirectHosts("*.mydomain.com", "app.mydomain.com"))
	for _, tc := range []struct {
		name string
		uri  string
		ok   bool
	}{
		{"exact", "https://app.mydomain.com/cb", true},
		{"suffix", "https://x.mydomain.com/cb", true},
		{"ascii upper case", "https://X.MyDomain.COM/cb", true},
		{"dotted capital I (U+0130) in a wildcard match", "https://x.mydoma%C4%B0n.com/cb", false},
		{"dotted capital I (U+0130) in an exact match", "https://app.mydoma%C4%B0n.com/cb", false},
		{"other host", "https://evil.example/cb", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{tc.uri}})
			if tc.ok != (oerr == nil) {
				t.Fatalf("Register(%q) = %v, want ok=%v", tc.uri, oerr, tc.ok)
			}
			if !tc.ok && oerr.Code != oauth.CodeInvalidRedirectURI {
				t.Fatalf("code = %s, want invalid_redirect_uri", oerr.Code)
			}
		})
	}
}

func TestRedirectNonASCIIHostRefusedWithoutAllowList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{"https://x.mydoma%C4%B0n.com/cb"}})
	if oerr == nil || oerr.Code != oauth.CodeInvalidRedirectURI {
		t.Fatalf("Register = %v, want invalid_redirect_uri", oerr)
	}
}

// TestDefaultAuthorizeLimitCannotFillTheStore replays the reviewer's probe:
// one /48 (400 distinct /64s, each with its burst) used to fill a
// MemoryStore and lock everyone out for the request TTL.
func TestDefaultAuthorizeLimitCannotFillTheStore(t *testing.T) {
	t.Parallel()
	clock := newClock()
	st := oauth.NewMemoryStore[grantPayload]()
	st.MaxRequests = 500 // the default 10000 would only make the test slower
	srv, err := oauth.New[grantPayload](st,
		oauth.WithIssuer(testIssuer), oauth.WithResource(testResource), oauth.WithClock(clock.Now),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}}), oauth.WithDCR(0))
	if err != nil {
		t.Fatal(err)
	}
	reg, oerr := srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}})
	if oerr != nil {
		t.Fatal(oerr)
	}
	p := oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: testRedirect, Scope: "read",
		CodeChallenge: challenge(testVerifier), CodeChallengeMethod: "S256",
	}
	accepted := 0
	for i := range 400 {
		ip := fmt.Sprintf("2001:db8:abcd:%x::1", i)
		for range 30 {
			if _, oerr := srv.Authorize(t.Context(), ip, p); oerr == nil {
				accepted++
			}
		}
	}
	if accepted == 0 || accepted > 150 {
		t.Fatalf("accepted %d requests from one /48, want at most the ceiling's burst (about 100)", accepted)
	}
	// The flood is over, the store is nowhere near full: a legitimate user
	// is served again as soon as the ceiling refills, not after the TTL.
	clock.Advance(time.Minute)
	if _, oerr := srv.Authorize(t.Context(), "198.51.100.7", p); oerr != nil {
		t.Fatalf("legitimate Authorize after the flood: %v", oerr)
	}
}

func TestPurgeRemovesExpiredPendingRequestsAtExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.register(t)
	handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	digest, err := token.NewSHA256("oauth").Digest(handle)
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(oauth.DefaultRequestTTL / 2)
	if err := e.srv.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Request(t.Context(), digest); err != nil {
		t.Fatalf("a live request was purged: %v", err)
	}
	e.clock.Advance(oauth.DefaultRequestTTL)
	if err := e.srv.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Request(t.Context(), digest); err == nil {
		t.Fatal("an expired request survived Purge (it used to be kept for 24 hours)")
	}
}

func TestNoRefreshTokenForClientsWithoutTheGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		grants []string
		want   bool
	}{
		{"default grants", nil, true},
		{"both grants", []string{"authorization_code", "refresh_token"}, true},
		{"authorization_code only", []string{"authorization_code"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			out, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}, GrantTypes: tc.grants})
			if oerr != nil {
				t.Fatal(oerr)
			}
			q := e.approve(t, out.ClientID, testRedirect)
			resp, oerr := e.srv.Token(t.Context(), testIP, codeForm(out.ClientID, q.Get("code"), testRedirect, testVerifier), nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			if got := resp.RefreshToken != ""; got != tc.want {
				t.Fatalf("refresh token issued = %v, want %v", got, tc.want)
			}
			if resp.AccessToken == "" {
				t.Fatal("no access token")
			}
		})
	}
}

func TestRefreshRefusedForGrantWithoutTheGrantType(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// A grant that is marked NoRefresh, with a refresh token a store from
	// before the flag might still hold.
	_, resp := e.tokens(t)
	gs, err := e.srv.Grants(t.Context(), "user-1")
	if err != nil || len(gs) != 1 {
		t.Fatalf("Grants = %v, %v", gs, err)
	}
	g := gs[0]
	g.NoRefresh = true
	if err := e.store.PutGrant(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	_, oerr := e.srv.Token(t.Context(), testIP, refreshForm(g.ClientID, resp.RefreshToken), nil)
	if oerr == nil || oerr.Code != oauth.CodeUnauthorizedClient {
		t.Fatalf("refresh = %v, want unauthorized_client", oerr)
	}
}
