package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/ratelimit"
)

func (e *env) registerConfidential(tb testing.TB) *oauth.Registration {
	tb.Helper()
	out, oerr := e.srv.Register(tb.Context(), testIP, oauth.Registration{
		ClientName: "Backend", RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "client_secret_basic",
	})
	if oerr != nil {
		tb.Fatal(oerr)
	}
	return out
}

// revokeWith checks a client's credentials through the revocation endpoint,
// which authenticates the client and accepts an unknown token.
func (e *env) revokeWith(ctx context.Context, id, secret string) *oauth.Error {
	return e.srv.Revoke(ctx, testIP, url.Values{"token": {"x"}, "client_id": {id}, "client_secret": {secret}}, nil)
}

func TestConfidentialRegistrationOffByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, method := range []string{"client_secret_basic", "client_secret_post"} {
		_, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{
			RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: method,
		})
		if oerr == nil || oerr.Code != oauth.CodeInvalidClientMetadata {
			t.Fatalf("%s: err = %v, want invalid_client_metadata", method, oerr)
		}
	}
	if got := e.srv.Metadata().TokenEndpointAuthMethodsSupported; !slices.Equal(got, []string{"none"}) {
		t.Fatalf("auth methods = %v", got)
	}
}

func TestConfidentialClientOptions(t *testing.T) {
	t.Parallel()
	plain := struct{ oauth.Store[grantPayload] }{oauth.NewMemoryStore[grantPayload]()}
	tests := []struct {
		name  string
		store oauth.Store[grantPayload]
		opts  []oauth.Option
	}{
		{"without DCR", oauth.NewMemoryStore[grantPayload](), []oauth.Option{oauth.WithConfidentialClients()}},
		{"store without ClientSecretStore", plain, []oauth.Option{oauth.WithDCR(0), oauth.WithConfidentialClients()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := oauth.New(tt.store, append(tt.opts, oauth.WithIssuer(testIssuer))...)
			if !errors.Is(err, oauth.ErrInvalidOption) {
				t.Fatalf("New = %v, want ErrInvalidOption", err)
			}
		})
	}
	srv, err := oauth.New[grantPayload](plain, oauth.WithIssuer(testIssuer))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.RotateClientSecret(t.Context(), "x", 0); !errors.Is(err, oauth.ErrInvalidOption) {
		t.Fatalf("RotateClientSecret = %v, want ErrInvalidOption", err)
	}
}

func TestConfidentialRegistration(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients())
	reg := e.registerConfidential(t)
	if !strings.HasPrefix(reg.ClientID, "oauth_cc_") || !strings.HasPrefix(reg.ClientSecret, "oauth_cs_") ||
		reg.ClientSecretExpiresAt == nil || *reg.ClientSecretExpiresAt != 0 || reg.TokenEndpointAuthMethod != "client_secret_basic" {
		t.Fatalf("unexpected registration: %+v", reg)
	}
	c, err := e.store.Client(t.Context(), reg.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	if c.AuthMethod != "client_secret_basic" || len(c.SecretDigest) == 0 || bytes.Contains(c.SecretDigest, []byte(reg.ClientSecret)) {
		t.Fatalf("stored client = %+v", c)
	}
	public, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}})
	if oerr != nil {
		t.Fatal(oerr)
	}
	if !strings.HasPrefix(public.ClientID, "oauth_cl_") || public.ClientSecret != "" || public.ClientSecretExpiresAt != nil ||
		public.TokenEndpointAuthMethod != "none" {
		t.Fatalf("public registration changed: %+v", public)
	}
	_, oerr = e.srv.Register(t.Context(), testIP, oauth.Registration{ //nolint:gosec // a method name, not a credential
		RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "private_key_jwt",
	})
	if oerr == nil || oerr.Code != oauth.CodeInvalidClientMetadata {
		t.Fatalf("private_key_jwt: %v", oerr)
	}
	want := []string{"none", "client_secret_basic", "client_secret_post"}
	if got := e.srv.Metadata().TokenEndpointAuthMethodsSupported; !slices.Equal(got, want) {
		t.Fatalf("auth methods = %v", got)
	}
}

func TestConfidentialClientFlow(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients())
	reg := e.registerConfidential(t)
	q := e.approve(t, reg.ClientID, testRedirect)
	c, err := e.store.Client(t.Context(), reg.ClientID)
	if err != nil || c.LastUsedAt.IsZero() || len(c.SecretDigest) == 0 {
		t.Fatalf("after approval: %+v, %v", c, err)
	}
	form := codeForm(reg.ClientID, q.Get("code"), testRedirect, testVerifier)
	for name, secret := range map[string]string{
		"no secret": "", "wrong secret": "oauth_cs_" + strings.Repeat("A", 43), "malformed secret": "nope",
	} {
		f := codeForm(reg.ClientID, q.Get("code"), testRedirect, testVerifier)
		f.Set("client_secret", secret)
		if _, oerr := e.srv.Token(t.Context(), testIP, f, nil); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
			t.Fatalf("%s: %v", name, oerr)
		}
	}
	// The secret works as Basic credentials over HTTP.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth(reg.ClientID, reg.ClientSecret)
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("token = %d %s", w.Code, w.Body)
	}
	var tok oauth.TokenResponse
	if err := json.Unmarshal(w.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	// Refresh needs the secret too, and takes it in the body.
	refresh := refreshForm(reg.ClientID, tok.RefreshToken)
	if _, oerr := e.srv.Token(t.Context(), testIP, refresh, nil); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("refresh without a secret: %v", oerr)
	}
	refresh.Set("client_secret", reg.ClientSecret)
	e.clock.Advance(time.Hour) // past the address's backoff
	if _, oerr := e.srv.Token(t.Context(), testIP, refresh, nil); oerr != nil {
		t.Fatal(oerr)
	}
}

// A confidential client ID never authenticates as a public client, also when
// its record has lost its secret, or the options are off again.
func TestConfidentialClientFailsClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients())
	reg := e.registerConfidential(t)

	off, err := oauth.New[grantPayload](e.store, oauth.WithIssuer(testIssuer), oauth.WithClock(e.clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"token": {"x"}, "client_id": {reg.ClientID}}
	if oerr := off.Revoke(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("options off, no secret: %v", oerr)
	}
	form.Set("client_secret", reg.ClientSecret)
	if oerr := off.Revoke(t.Context(), testIP, form, nil); oerr != nil {
		t.Fatalf("options off, secret: %v", oerr)
	}

	c, err := e.store.Client(t.Context(), reg.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	c.SecretDigest = nil
	if err := e.store.PutClient(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"", reg.ClientSecret} {
		if oerr := e.revokeWith(t.Context(), reg.ClientID, secret); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
			t.Fatalf("lost digest, secret %d bytes: %v", len(secret), oerr)
		}
	}
}

type countingBackoffStore struct {
	*ratelimit.MemoryStore

	keys *[]string
}

func (s countingBackoffStore) Get(ctx context.Context, key string) (ratelimit.BackoffState, bool, error) {
	*s.keys = append(*s.keys, key)
	return s.MemoryStore.Get(ctx, key)
}

// Made-up IDs cost the same backoff steps as a wrong secret, but under keys of
// the address only: they leave no state of their own behind.
func TestUnknownConfidentialIDWritesNoBackoffPerID(t *testing.T) {
	t.Parallel()
	var keys []string
	e := newEnv(t, oauth.WithLimits(oauth.Limits{
		ClientAuth: ratelimit.NewBackoff(countingBackoffStore{&ratelimit.MemoryStore{}, &keys}, ratelimit.WithFree(100)),
	}))
	for _, c := range []string{"A", "B", "C"} {
		id := "oauth_cc_" + strings.Repeat(c, 43)
		for _, secret := range []string{"", "guess"} {
			form := url.Values{"token": {"x"}, "client_id": {id}, "client_secret": {secret}}
			oerr := e.srv.Revoke(t.Context(), testIP, form, nil)
			if secret == "" && oerr != nil {
				t.Fatalf("revoke without a secret: %v", oerr)
			}
			if secret != "" && (oerr == nil || oerr.Code != oauth.CodeInvalidClient) {
				t.Fatalf("revoke with a secret: %v", oerr)
			}
			form = codeForm(id, "oauth_ac_"+strings.Repeat("A", 43), testRedirect, strings.Repeat("v", 43))
			form.Set("client_secret", secret)
			want := oauth.CodeInvalidGrant
			if secret != "" {
				want = oauth.CodeInvalidClient
			}
			if _, oerr := e.srv.Token(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != want {
				t.Fatalf("token, secret %q: %v, want %s", secret, oerr, want)
			}
		}
	}
	if len(keys) == 0 {
		t.Fatal("no backoff steps: an unknown ID is cheaper than a wrong secret")
	}
	for _, k := range keys {
		if k != "oauth-unknown:"+testIP && k != "oauth-ip-unknown:"+testIP {
			t.Fatalf("backoff key: %q", k)
		}
	}
}

// forgetfulStore loses a client's record, as an application deleting it would.
type forgetfulStore struct {
	*oauth.MemoryStore[grantPayload]

	forgotten string
}

func (s *forgetfulStore) Client(ctx context.Context, id string) (oauth.Client, error) {
	if id == s.forgotten {
		return oauth.Client{}, oauth.ErrNotFound
	}
	return s.MemoryStore.Client(ctx, id)
}

// The codes and refresh tokens of a confidential client whose record is gone
// buy nothing without the secret.
func TestDeletedConfidentialClientGetsNoTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients())
	reg := e.registerConfidential(t)
	st := &forgetfulStore{MemoryStore: e.store}
	srv, err := oauth.New[grantPayload](st, oauth.WithIssuer(testIssuer), oauth.WithClock(e.clock.Now),
		oauth.WithResource(testResource), oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}))
	if err != nil {
		t.Fatal(err)
	}
	approve := func() url.Values {
		q := e.approve(t, reg.ClientID, testRedirect)
		return codeForm(reg.ClientID, q.Get("code"), testRedirect, testVerifier)
	}
	first := approve()
	first.Set("client_secret", reg.ClientSecret)
	tokens, oerr := srv.Token(t.Context(), testIP, first, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	code := approve()
	st.forgotten = reg.ClientID
	for name, form := range map[string]url.Values{"code": code, "refresh": refreshForm(reg.ClientID, tokens.RefreshToken)} {
		if _, oerr := srv.Token(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
			t.Fatalf("%s: %v, want invalid_grant", name, oerr)
		}
	}
}

func TestConfidentialClientBackoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients())
	reg := e.registerConfidential(t)
	var oerr *oauth.Error
	for range 10 {
		oerr = e.revokeWith(t.Context(), reg.ClientID, "wrong")
		if oerr.Status == http.StatusTooManyRequests {
			break
		}
	}
	if oerr.Status != http.StatusTooManyRequests || oerr.RetryAfter <= 0 {
		t.Fatalf("no backoff: %v", oerr)
	}
	// Blocked even with the right secret, until the delay is over.
	if oerr := e.revokeWith(t.Context(), reg.ClientID, reg.ClientSecret); oerr == nil || oerr.Status != http.StatusTooManyRequests {
		t.Fatalf("right secret while blocked: %v", oerr)
	}
	e.clock.Advance(time.Hour)
	if oerr := e.revokeWith(t.Context(), reg.ClientID, reg.ClientSecret); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestRotateClientSecret(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients())
	reg := e.registerConfidential(t)
	ctx := t.Context()
	works := func(secret string) bool {
		t.Helper()
		e.clock.Advance(time.Hour) // past any backoff
		return e.revokeWith(ctx, reg.ClientID, secret) == nil
	}
	rotate := func(grace time.Duration) string {
		t.Helper()
		s, err := e.srv.RotateClientSecret(ctx, reg.ClientID, grace)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := reg.ClientSecret
	second := rotate(24 * time.Hour)
	if first == second || !works(first) || !works(second) {
		t.Fatal("both secrets must work during the grace period")
	}
	e.clock.Advance(24 * time.Hour)
	if works(first) || !works(second) {
		t.Fatal("the old secret must stop working after the grace period")
	}
	third := rotate(24 * time.Hour)
	fourth := rotate(24 * time.Hour)
	if works(second) || !works(third) || !works(fourth) {
		t.Fatal("only the last two secrets may work")
	}
	fifth := rotate(0)
	if works(third) || works(fourth) || !works(fifth) {
		t.Fatal("without grace only the new secret may work")
	}
	if !e.events.has(oauth.EventClientSecretRotated, "") {
		t.Fatal("no audit event")
	}

	public := e.register(t)
	for name, tc := range map[string]struct {
		id    string
		grace time.Duration
		want  error
	}{
		"public client": {public, 0, oauth.ErrNotFound},
		"unknown":       {"oauth_cc_" + strings.Repeat("A", 43), 0, oauth.ErrNotFound},
		"negative":      {reg.ClientID, -time.Second, oauth.ErrInvalidOption},
	} {
		if s, err := e.srv.RotateClientSecret(ctx, tc.id, tc.grace); !errors.Is(err, tc.want) || s != "" {
			t.Fatalf("%s: %q, %v; want %v", name, s, err, tc.want)
		}
	}
}

// A secret stored under an older hashing key keeps working after the key is
// rotated.
func TestConfidentialClientHasherKeyRotation(t *testing.T) {
	t.Parallel()
	old := token.HMACKey{Version: 1, Secret: bytes.Repeat([]byte{1}, token.MinKeyLen)}
	next := token.HMACKey{Version: 2, Secret: bytes.Repeat([]byte{2}, token.MinKeyLen)}
	hasher := func(keys ...token.HMACKey) oauth.Option {
		h, err := token.NewHMAC("oauth", keys...)
		if err != nil {
			t.Fatal(err)
		}
		return oauth.WithHasher(h)
	}
	e := newEnv(t, oauth.WithConfidentialClients(), hasher(old))
	reg := e.registerConfidential(t)
	srv, err := oauth.New[grantPayload](e.store, oauth.WithIssuer(testIssuer), hasher(next, old))
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"token": {"x"}, "client_id": {reg.ClientID}, "client_secret": {reg.ClientSecret}}
	if oerr := srv.Revoke(t.Context(), testIP, form, nil); oerr != nil {
		t.Fatal(oerr)
	}
}

type brokenClientStore struct {
	*oauth.MemoryStore[grantPayload]
}

var errBroken = errors.New("broken")

func (brokenClientStore) Client(context.Context, string) (oauth.Client, error) {
	return oauth.Client{}, errBroken
}

func (brokenClientStore) RotateClientSecret(context.Context, string, []byte, time.Time) error {
	return errBroken
}

func TestConfidentialClientStoreErrors(t *testing.T) {
	t.Parallel()
	srv, err := oauth.New[grantPayload](brokenClientStore{oauth.NewMemoryStore[grantPayload]()}, oauth.WithIssuer(testIssuer))
	if err != nil {
		t.Fatal(err)
	}
	id := "oauth_cc_" + strings.Repeat("A", 43)
	form := url.Values{"token": {"x"}, "client_id": {id}, "client_secret": {"s"}}
	// An outage is a server error and does not count as a failed guess.
	for range 10 {
		if oerr := srv.Revoke(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeServerError {
			t.Fatalf("Revoke = %v, want server_error", oerr)
		}
	}
	if _, err := srv.RotateClientSecret(t.Context(), id, 0); !errors.Is(err, errBroken) {
		t.Fatalf("RotateClientSecret = %v", err)
	}
}

type failingHasher struct{}

func (failingHasher) Digest(string) ([]byte, error)    { return nil, errBroken }
func (failingHasher) Digests(string) ([][]byte, error) { return nil, errBroken }

// Without a digest there is no secret to hand out.
func TestConfidentialClientHasherError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients(), oauth.WithHasher(failingHasher{}))
	_, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{
		RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "client_secret_post",
	})
	if oerr == nil || oerr.Code != oauth.CodeServerError {
		t.Fatalf("Register = %v, want server_error", oerr)
	}
	s, err := e.srv.RotateClientSecret(t.Context(), "oauth_cc_"+strings.Repeat("A", 43), 0)
	if !errors.Is(err, errBroken) || s != "" {
		t.Fatalf("RotateClientSecret = %q, %v", s, err)
	}
}

type brokenBackoffStore struct{ *ratelimit.MemoryStore }

func (brokenBackoffStore) Get(context.Context, string) (ratelimit.BackoffState, bool, error) {
	return ratelimit.BackoffState{}, false, errBroken
}

// A throttle that cannot be read refuses the right secret too.
func TestConfidentialClientThrottleError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients(), oauth.WithLimits(oauth.Limits{
		ClientAuth: ratelimit.NewBackoff(brokenBackoffStore{&ratelimit.MemoryStore{}}),
	}))
	reg := e.registerConfidential(t)
	if oerr := e.revokeWith(t.Context(), reg.ClientID, reg.ClientSecret); oerr == nil || oerr.Code != oauth.CodeServerError {
		t.Fatalf("Revoke = %v, want server_error", oerr)
	}
}

func TestMemoryStoreClientSecretErrors(t *testing.T) {
	t.Parallel()
	st := oauth.NewMemoryStore[grantPayload]()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context //nolint:containedctx // a test case input
		want error
	}{
		"missing client": {t.Context(), oauth.ErrNotFound},
		"canceled":       {canceled, context.Canceled},
	} {
		if err := st.RotateClientSecret(tc.ctx, "missing", []byte("d"), time.Time{}); !errors.Is(err, tc.want) {
			t.Fatalf("%s: RotateClientSecret = %v", name, err)
		}
		if err := st.MarkClientUsed(tc.ctx, "missing", time.Time{}); !errors.Is(err, tc.want) {
			t.Fatalf("%s: MarkClientUsed = %v", name, err)
		}
	}
}
