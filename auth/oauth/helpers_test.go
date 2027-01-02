package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/ratelimit"
)

const (
	testIssuer   = "https://auth.example.com"
	testResource = "https://mcp.example.com/mcp"
	testRedirect = "https://app.example.org/callback"
	testIP       = "192.0.2.10"
	// testVerifier is a valid PKCE code verifier (43 characters).
	testVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
)

// grantPayload is the application payload the tests store in grants.
type grantPayload struct{ Project string }

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock {
	return &fakeClock{t: time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type eventLog struct {
	mu     sync.Mutex
	events []oauth.Event
}

func (l *eventLog) hook(_ context.Context, e oauth.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) has(typ oauth.EventType, reason string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.events {
		if e := &l.events[i]; e.Type == typ && (reason == "" || e.Reason == reason) {
			return true
		}
	}
	return false
}

type env struct {
	srv    *oauth.Server[grantPayload]
	store  *oauth.MemoryStore[grantPayload]
	clock  *fakeClock
	events *eventLog
}

func newEnv(tb testing.TB, opts ...oauth.Option) *env {
	tb.Helper()
	e := &env{store: oauth.NewMemoryStore[grantPayload](), clock: newClock(), events: &eventLog{}}
	base := []oauth.Option{
		oauth.WithIssuer(testIssuer),
		oauth.WithResource(testResource),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read", Description: "Read data"}, {Name: "write", Description: "Change data"}}),
		oauth.WithDCR(0),
		oauth.WithClock(e.clock.Now),
		oauth.WithAudit(e.events.hook),
		oauth.WithLimits(oauth.Limits{
			Register:  ratelimit.NewBucket(1000, 1000),
			Authorize: ratelimit.NewBucket(1000, 1000),
			Token:     ratelimit.NewBucket(1000, 1000),
			Revoke:    ratelimit.NewBucket(1000, 1000),
		}),
	}
	srv, err := oauth.New[grantPayload](e.store, append(base, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	e.srv = srv
	return e
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// register registers a public client with the standard redirect URI.
func (e *env) register(tb testing.TB) string {
	tb.Helper()
	out, oerr := e.srv.Register(tb.Context(), testIP, oauth.Registration{
		ClientName: "Test client", RedirectURIs: []string{testRedirect, "http://127.0.0.1/cb"},
	})
	if oerr != nil {
		tb.Fatal(oerr)
	}
	return out.ClientID
}

func (e *env) params(clientID, redirect string) oauth.AuthorizeParams {
	return oauth.AuthorizeParams{
		ResponseType: "code", ClientID: clientID, RedirectURI: redirect, Scope: "read write", State: "xyz",
		CodeChallenge: challenge(testVerifier), CodeChallengeMethod: "S256", Resources: []string{testResource},
	}
}

// approve runs authorize and decide and returns the redirect's query.
func (e *env) approve(tb testing.TB, clientID, redirect string) url.Values {
	tb.Helper()
	handle, oerr := e.srv.Authorize(tb.Context(), testIP, e.params(clientID, redirect))
	if oerr != nil {
		tb.Fatalf("Authorize: %v", oerr)
	}
	loc, err := e.srv.Decide(tb.Context(), handle, "user-1", true, grantPayload{Project: "p1"})
	if err != nil {
		tb.Fatalf("Decide: %v", err)
	}
	u, err := url.Parse(loc)
	if err != nil {
		tb.Fatal(err)
	}
	return u.Query()
}

func codeForm(clientID, code, redirect, verifier string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"redirect_uri": {redirect}, "code_verifier": {verifier},
	}
}

func refreshForm(clientID, refresh string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {refresh}}
}

// tokens runs the whole flow for a fresh client and returns its tokens.
func (e *env) tokens(tb testing.TB) (clientID string, resp *oauth.TokenResponse) {
	tb.Helper()
	clientID = e.register(tb)
	q := e.approve(tb, clientID, testRedirect)
	resp, oerr := e.srv.Token(tb.Context(), testIP, codeForm(clientID, q.Get("code"), testRedirect, testVerifier), nil)
	if oerr != nil {
		tb.Fatalf("Token: %v", oerr)
	}
	return clientID, resp
}
