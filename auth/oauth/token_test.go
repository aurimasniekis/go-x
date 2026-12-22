package oauth_test

import (
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestTokenCodeRejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	other := e.register(t)
	tests := []struct {
		name string
		// mutate gets the valid form for the client and returns the form to send.
		mutate func(f url.Values)
		code   oauth.ErrorCode
		status int
	}{
		{"wrong verifier", func(f url.Values) { f.Set("code_verifier", strings.Repeat("a", 43)) }, oauth.CodeInvalidGrant, 400},
		{"verifier too short", func(f url.Values) { f.Set("code_verifier", "short") }, oauth.CodeInvalidRequest, 400},
		{"verifier bad charset", func(f url.Values) { f.Set("code_verifier", strings.Repeat("+", 43)) }, oauth.CodeInvalidRequest, 400},
		{"verifier too long", func(f url.Values) { f.Set("code_verifier", strings.Repeat("a", 129)) }, oauth.CodeInvalidRequest, 400},
		{"no verifier", func(f url.Values) { f.Del("code_verifier") }, oauth.CodeInvalidRequest, 400},
		{"no redirect", func(f url.Values) { f.Del("redirect_uri") }, oauth.CodeInvalidRequest, 400},
		{"other redirect", func(f url.Values) { f.Set("redirect_uri", "https://app.example.org/other") }, oauth.CodeInvalidGrant, 400},
		{"redirect port differs", func(f url.Values) { f.Set("redirect_uri", testRedirect+"?x=1") }, oauth.CodeInvalidGrant, 400},
		{"no code", func(f url.Values) { f.Del("code") }, oauth.CodeInvalidRequest, 400},
		{"garbage code", func(f url.Values) { f.Set("code", "garbage") }, oauth.CodeInvalidGrant, 400},
		{"unknown code", func(f url.Values) { f.Set("code", "oauth_ac_"+strings.Repeat("A", 43)) }, oauth.CodeInvalidGrant, 400},
		{"access token as code", func(f url.Values) { f.Set("code", "oauth_at_"+strings.Repeat("A", 43)) }, oauth.CodeInvalidGrant, 400},
		{"other client", func(f url.Values) { f.Set("client_id", other) }, oauth.CodeInvalidGrant, 400},
		{"no client", func(f url.Values) { f.Del("client_id") }, oauth.CodeInvalidRequest, 400},
		{"secret for public client", func(f url.Values) { f.Set("client_secret", "x") }, oauth.CodeInvalidClient, 401},
		{"other resource", func(f url.Values) { f.Set("resource", "https://other.example.com") }, oauth.CodeInvalidTarget, 400},
		{"repeated code", func(f url.Values) { f.Add("code", "again") }, oauth.CodeInvalidRequest, 400},
		{"no grant type", func(f url.Values) { f.Del("grant_type") }, oauth.CodeInvalidRequest, 400},
		{"password grant", func(f url.Values) { f.Set("grant_type", "password") }, oauth.CodeUnsupportedGrantType, 400},
		{"client credentials", func(f url.Values) { f.Set("grant_type", "client_credentials") }, oauth.CodeUnsupportedGrantType, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clientID := e.register(t)
			q := e.approve(t, clientID, testRedirect)
			form := codeForm(clientID, q.Get("code"), testRedirect, testVerifier)
			tt.mutate(form)
			resp, oerr := e.srv.Token(t.Context(), testIP, form, nil)
			if oerr == nil {
				t.Fatalf("accepted: %+v", resp)
			}
			if oerr.Code != tt.code || oerr.Status != tt.status {
				t.Fatalf("got %s/%d (%v), want %s/%d", oerr.Code, oerr.Status, oerr, tt.code, tt.status)
			}
			if resp != nil {
				t.Fatal("response returned with an error")
			}
		})
	}
}

func TestCodeSingleUseAndReplayRevokes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	q := e.approve(t, clientID, testRedirect)
	form := codeForm(clientID, q.Get("code"), testRedirect, testVerifier)
	tok, oerr := e.srv.Token(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	if _, oerr := e.srv.Token(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("replay: %v", oerr)
	}
	if !e.events.has(oauth.EventReuseDetected, "code") {
		t.Fatal("no audit event for the replay")
	}
	if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("tokens of a replayed code survived: %v", err)
	}
	if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr == nil {
		t.Fatal("refresh token of a replayed code survived")
	}
}

func TestCodeExpiresAfter60Seconds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	q := e.approve(t, clientID, testRedirect)
	e.clock.Advance(60 * time.Second)
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(clientID, q.Get("code"), testRedirect, testVerifier), nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("expired code: %v", oerr)
	}
}

// exchanges are the ways to run a code exchange.
var exchanges = map[string]struct{ transactor, callerTx bool }{
	"plain":      {},
	"transactor": {transactor: true},
	"TokenTx":    {transactor: true, callerTx: true},
}

// exchange sends form to the token endpoint and returns the refusal, or nil.
func exchange(t *testing.T, e *txEnv, callerTx bool, form url.Values) *oauth.Error {
	t.Helper()
	if !callerTx {
		_, oerr := e.srv.Token(t.Context(), testIP, form, nil)
		return oerr
	}
	req, oerr := e.srv.PrepareToken(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	var res oauth.TokenResult
	if err := inTx(t.Context(), e, func(q oauth.TxQuerier) (err error) {
		res, err = e.srv.TokenTx(t.Context(), q, req)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return res.Refused
}

func TestExpiredUnusedCodeIsNeverReuse(t *testing.T) {
	t.Parallel()
	for name, tt := range exchanges {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newTxEnv(t, tt.transactor)
			clientID := e.register(t)
			form := codeForm(clientID, e.approve(t, clientID, testRedirect).Get("code"), testRedirect, testVerifier)
			e.clock.Advance(time.Minute)
			for attempt := range 3 {
				if oerr := exchange(t, e, tt.callerTx, form); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
					t.Fatalf("attempt %d: %v, want invalid_grant", attempt, oerr)
				}
			}
			if h, a := e.count(oauth.EventReuseDetected); h != 0 || a != 0 {
				t.Fatalf("reuse events: hook %d, audit %d", h, a)
			}
			gs, err := e.srv.Grants(t.Context(), "user-1")
			if err != nil || len(gs) != 1 || !gs[0].RevokedAt.IsZero() {
				t.Fatalf("the grant must survive: %+v, %v", gs, err)
			}
		})
	}
}

func TestUsedCodeReplayedAfterExpiryRevokes(t *testing.T) {
	t.Parallel()
	for name, tt := range exchanges {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newTxEnv(t, tt.transactor)
			form, access := reuse(t, e, "authorization_code")
			e.clock.Advance(time.Minute)
			if oerr := exchange(t, e, tt.callerTx, form); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
				t.Fatalf("replay: %v, want invalid_grant", oerr)
			}
			if h, a := e.count(oauth.EventReuseDetected); h+a != 1 {
				t.Fatalf("reuse events: hook %d, audit %d", h, a)
			}
			if _, err := e.srv.Authenticate(t.Context(), access); !errors.Is(err, oauth.ErrInvalidToken) {
				t.Fatalf("access token after replay: %v", err)
			}
		})
	}
}

func TestCodeJustBeforeExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	q := e.approve(t, clientID, testRedirect)
	e.clock.Advance(59 * time.Second)
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(clientID, q.Get("code"), testRedirect, testVerifier), nil); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestConcurrentCodeExchangeHasAtMostOneWinner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	q := e.approve(t, clientID, testRedirect)
	var mu sync.Mutex
	var tokens []string
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if resp, oerr := e.srv.Token(t.Context(), testIP, codeForm(clientID, q.Get("code"), testRedirect, testVerifier), nil); oerr == nil {
				mu.Lock()
				tokens = append(tokens, resp.AccessToken)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(tokens) > 1 {
		t.Fatalf("%d exchanges of one code succeeded, want at most 1", len(tokens))
	}
	// A loser that arrives after the winner is a replay and ends the grant:
	// the winner's token then works only if no replay was seen.
	replayed := e.events.has(oauth.EventReuseDetected, "code")
	for _, tok := range tokens {
		_, err := e.srv.Authenticate(t.Context(), tok)
		if (err == nil) == replayed {
			t.Fatalf("replayed = %v but Authenticate = %v", replayed, err)
		}
	}
}

func TestConcurrentRefreshHasOneWinner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID, tok := e.tokens(t)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d refreshes of one token succeeded, want 1", wins.Load())
	}
}

func TestRefreshRejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name   string
		mutate func(clientID string, tok *oauth.TokenResponse, f url.Values)
		code   oauth.ErrorCode
	}{
		{"no token", func(_ string, _ *oauth.TokenResponse, f url.Values) { f.Del("refresh_token") }, oauth.CodeInvalidRequest},
		{"garbage", func(_ string, _ *oauth.TokenResponse, f url.Values) { f.Set("refresh_token", "x") }, oauth.CodeInvalidGrant},
		{"unknown", func(_ string, _ *oauth.TokenResponse, f url.Values) {
			f.Set("refresh_token", "oauth_rt_"+strings.Repeat("B", 43))
		}, oauth.CodeInvalidGrant},
		{"access token", func(_ string, tok *oauth.TokenResponse, f url.Values) { f.Set("refresh_token", tok.AccessToken) }, oauth.CodeInvalidGrant},
		{"other client", func(_ string, _ *oauth.TokenResponse, f url.Values) { f.Set("client_id", e.register(t)) }, oauth.CodeInvalidGrant},
		{"scope broadening", func(_ string, _ *oauth.TokenResponse, f url.Values) { f.Set("scope", "read write admin") }, oauth.CodeInvalidScope},
		{"other resource", func(_ string, _ *oauth.TokenResponse, f url.Values) { f.Set("resource", "https://other.example.com") }, oauth.CodeInvalidTarget},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clientID, tok := e.tokens(t)
			form := refreshForm(clientID, tok.RefreshToken)
			tt.mutate(clientID, tok, form)
			if _, oerr := e.srv.Token(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != tt.code {
				t.Fatalf("err = %v, want %s", oerr, tt.code)
			}
			// A refused request must not have used up the token.
			if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr != nil {
				t.Fatalf("legitimate refresh failed after a rejected one: %v", oerr)
			}
		})
	}
}

func TestRefreshWithSameScopeAndResource(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID, tok := e.tokens(t)
	f := refreshForm(clientID, tok.RefreshToken)
	f.Set("scope", "write read")
	f.Set("resource", testResource)
	if _, oerr := e.srv.Token(t.Context(), testIP, f, nil); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestRefreshExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID, tok := e.tokens(t)
	e.clock.Advance(oauth.DefaultRefreshTTL)
	if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("expired refresh token: %v", oerr)
	}
}

func TestGrantLifetimeCapsTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithTTLs(oauth.TTLs{Grant: 2 * time.Hour, Access: time.Hour}))
	clientID, tok := e.tokens(t)
	e.clock.Advance(90 * time.Minute)
	tok2, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	if tok2.ExpiresIn != 30*60 {
		t.Fatalf("ExpiresIn = %d, want the 30 minutes left of the grant", tok2.ExpiresIn)
	}
	e.clock.Advance(31 * time.Minute)
	if _, err := e.srv.Authenticate(t.Context(), tok2.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("token outlived its grant: %v", err)
	}
}

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID, tok := e.tokens(t)
	g, err := e.srv.Authenticate(t.Context(), tok.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"garbage", "Bearer x"},
		{"refresh token", tok.RefreshToken},
		{"unknown", "oauth_at_" + strings.Repeat("C", 43)},
		{"wrong kind prefix", "oauth_xx_" + strings.Repeat("C", 43)},
		{"truncated", tok.AccessToken[:len(tok.AccessToken)-1]},
		{"extended", tok.AccessToken + "A"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := e.srv.Authenticate(t.Context(), tt.raw); err != oauth.ErrInvalidToken { //nolint:errorlint // the contract is the unwrapped sentinel
				t.Fatalf("err = %v, want exactly ErrInvalidToken", err)
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		e := newEnv(t)
		_, tok := e.tokens(t)
		e.clock.Advance(time.Hour)
		if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
			t.Fatalf("expired token: %v", err)
		}
	})
	t.Run("revoked by user", func(t *testing.T) {
		e := newEnv(t)
		_, tok := e.tokens(t)
		g, _ := e.srv.Authenticate(t.Context(), tok.AccessToken)
		if err := e.srv.RevokeGrant(t.Context(), "someone-else", g.ID); !errors.Is(err, oauth.ErrNotFound) {
			t.Fatalf("revoking another user's grant: %v", err)
		}
		if err := e.srv.RevokeGrant(t.Context(), g.UserID, "missing"); !errors.Is(err, oauth.ErrNotFound) {
			t.Fatalf("revoking a missing grant: %v", err)
		}
		if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); err != nil {
			t.Fatalf("failed revocations affected the grant: %v", err)
		}
		if err := e.srv.RevokeGrant(t.Context(), g.UserID, g.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
			t.Fatalf("revoked grant still works: %v", err)
		}
	})
	t.Run("grant of another resource", func(t *testing.T) {
		e := newEnv(t)
		_, tok := e.tokens(t)
		g, _ := e.srv.Authenticate(t.Context(), tok.AccessToken)
		g.Resource = "https://other.example.com/mcp"
		if err := e.store.PutGrant(t.Context(), *g); err != nil {
			t.Fatal(err)
		}
		if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
			t.Fatalf("token for another audience accepted: %v", err)
		}
	})
	if g.ClientID != clientID {
		t.Fatal("unexpected client")
	}
}

func TestGrantsList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.tokens(t)
	e.tokens(t)
	gs, err := e.srv.Grants(t.Context(), "user-1")
	if err != nil || len(gs) != 2 {
		t.Fatalf("Grants = %v, %v", gs, err)
	}
	if gs, _ := e.srv.Grants(t.Context(), ""); gs != nil {
		t.Fatal("Grants of the empty user must be empty")
	}
}

func TestRevoke(t *testing.T) {
	t.Parallel()
	revokeForm := func(clientID, token string) url.Values {
		return url.Values{"client_id": {clientID}, "token": {token}}
	}
	tests := []struct {
		name  string
		token func(tok *oauth.TokenResponse) string
	}{
		{"refresh token", func(tok *oauth.TokenResponse) string { return tok.RefreshToken }},
		{"access token", func(tok *oauth.TokenResponse) string { return tok.AccessToken }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			clientID, tok := e.tokens(t)
			if oerr := e.srv.Revoke(t.Context(), testIP, revokeForm(clientID, tt.token(tok)), nil); oerr != nil {
				t.Fatal(oerr)
			}
			if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
				t.Fatalf("access token survived revocation: %v", err)
			}
			if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr == nil {
				t.Fatal("refresh token survived revocation")
			}
			if !e.events.has(oauth.EventRevoked, "client") {
				t.Fatal("no audit event")
			}
		})
	}
	t.Run("other client is a silent no-op", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, tok := e.tokens(t)
		other := e.register(t)
		if oerr := e.srv.Revoke(t.Context(), testIP, revokeForm(other, tok.RefreshToken), nil); oerr != nil {
			t.Fatal(oerr)
		}
		if _, err := e.srv.Authenticate(t.Context(), tok.AccessToken); err != nil {
			t.Fatalf("a client revoked another client's grant: %v", err)
		}
	})
	t.Run("unknown and malformed tokens succeed silently", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		clientID := e.register(t)
		for _, raw := range []string{"junk", "oauth_at_" + strings.Repeat("D", 43), "oauth_rt_" + strings.Repeat("D", 43)} {
			if oerr := e.srv.Revoke(t.Context(), testIP, revokeForm(clientID, raw), nil); oerr != nil {
				t.Fatalf("%q: %v", raw, oerr)
			}
		}
	})
	t.Run("missing token", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		if oerr := e.srv.Revoke(t.Context(), testIP, url.Values{"client_id": {e.register(t)}}, nil); oerr == nil || oerr.Code != oauth.CodeInvalidRequest {
			t.Fatalf("err = %v", oerr)
		}
	})
	t.Run("missing client", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, tok := e.tokens(t)
		if oerr := e.srv.Revoke(t.Context(), testIP, url.Values{"token": {tok.RefreshToken}}, nil); oerr == nil || oerr.Code != oauth.CodeInvalidRequest {
			t.Fatalf("err = %v", oerr)
		}
	})
}

func TestPurgeKeepsRecentRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID, tok := e.tokens(t)
	if err := e.srv.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr != nil {
		t.Fatal(oerr)
	}
	e.clock.Advance(oauth.DefaultGrantTTL + 48*time.Hour)
	if err := e.srv.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if gs, _ := e.srv.Grants(t.Context(), "user-1"); len(gs) != 0 {
		t.Fatalf("expired grants survived purge: %v", gs)
	}
}

func TestTokenRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithLimits(oauth.Limits{Token: ratelimit.NewBucket(1, 2, ratelimit.WithClock(newClock().Now))}))
	form := url.Values{"grant_type": {"password"}, "client_id": {"x"}}
	var limited *oauth.Error
	for range 5 {
		if _, oerr := e.srv.Token(t.Context(), testIP, form, nil); oerr != nil && oerr.Status == 429 {
			limited = oerr
		}
	}
	if limited == nil || limited.RetryAfter <= 0 || limited.Code != oauth.CodeTemporarilyUnavailable {
		t.Fatalf("rate limit error = %v", limited)
	}
	// Another network is unaffected.
	if _, oerr := e.srv.Token(t.Context(), "198.51.100.1", form, nil); oerr == nil || oerr.Status == 429 {
		t.Fatalf("limit leaked to another address: %v", oerr)
	}
}
