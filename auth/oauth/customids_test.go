package oauth_test

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/ratelimit"
)

func isAppID(id string) bool { return strings.HasPrefix(id, "app_") }

// appIDs is the option for IDs "app_1", "app_2", ...
func appIDs() oauth.Option {
	var n atomic.Int64
	return oauth.WithClientIDs(isAppID, func() (string, error) {
		return "app_" + strconv.FormatInt(n.Add(1), 10), nil
	})
}

// runClient authorizes, exchanges, refreshes and revokes with the client id,
// authenticating with secret when it is not "".
func runClient(t *testing.T, srv *oauth.Server[grantPayload], id, secret string) {
	t.Helper()
	_, code := approve(t, srv, id, managedRedirect)
	with := func(f url.Values) url.Values {
		if secret != "" {
			f.Set("client_secret", secret)
		}
		return f
	}
	resp, oerr := srv.Token(t.Context(), testIP, with(tokenForm(id, code, managedRedirect)), nil)
	if oerr != nil {
		t.Fatalf("exchange: %v", oerr)
	}
	resp, oerr = srv.Token(t.Context(), testIP, with(refreshForm(id, resp.RefreshToken)), nil)
	if oerr != nil {
		t.Fatalf("refresh: %v", oerr)
	}
	if oerr := srv.Revoke(t.Context(), testIP, with(revokeForm(id, resp.RefreshToken)), nil); oerr != nil {
		t.Fatalf("revoke: %v", oerr)
	}
	if _, err := srv.Authenticate(t.Context(), resp.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("after revoke: %v", err)
	}
}

// Clients moved over from another server keep their IDs and secrets, which
// are in that server's format.
func TestImportedClients(t *testing.T) {
	t.Parallel()
	hasher := token.NewSHA256("oauth")
	const secret = "an-imported-secret" //nolint:gosec // a test value
	digest, err := hasher.Digest(secret)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		client oauth.Client
		secret string
	}{
		{"public", oauth.Client{ID: "app_public", AuthMethod: "none"}, ""},
		{"confidential by method", oauth.Client{ID: "app_basic", AuthMethod: "client_secret_basic", SecretDigest: digest}, secret},
		{"confidential by digest", oauth.Client{ID: "app_digest", SecretDigest: digest}, secret},
		{"URL ID with metadata documents off", oauth.Client{ID: "https://app.example/client", SecretDigest: digest}, secret},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := oauth.NewMemoryStore[grantPayload]()
			c := tc.client
			c.Name, c.Managed, c.RedirectURIs = "App", true, []string{managedRedirect}
			if err := st.InsertClient(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			srv, _ := newManagedEnv(t, st, oauth.WithClientIDs(func(id string) bool {
				return isAppID(id) || strings.HasPrefix(id, "https://app.example/")
			}, nil))
			if tc.secret != "" {
				_, code := approve(t, srv, c.ID, managedRedirect)
				for _, bad := range []string{"", "wrong"} {
					form := tokenForm(c.ID, code, managedRedirect)
					form.Set("client_secret", bad)
					if _, oerr := srv.Token(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
						t.Fatalf("secret %q: %v", bad, oerr)
					}
				}
			}
			runClient(t, srv, c.ID, tc.secret)
		})
	}
}

func TestManagedClientsWithOwnIDs(t *testing.T) {
	t.Parallel()
	for name, confidential := range map[string]bool{"public": false, "confidential": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload](), appIDs())
			c, secret := create(t, srv, managedInput(), confidential)
			if c.ID != "app_1" || c.Confidential() != confidential {
				t.Fatalf("client = %+v", c)
			}
			runClient(t, srv, c.ID, secret)

			in := managedInput()
			in.Name = "Renamed"
			if got, err := srv.UpdateClient(t.Context(), c.ID, in); err != nil || got.Name != "Renamed" {
				t.Fatalf("UpdateClient = %+v, %v", got, err)
			}
			rotated, err := srv.RotateClientSecret(t.Context(), c.ID, 0)
			if confidential {
				if err != nil {
					t.Fatal(err)
				}
				runClient(t, srv, c.ID, rotated)
			} else if !errors.Is(err, oauth.ErrNotFound) {
				t.Fatalf("RotateClientSecret of a public client: %v", err)
			}
			if err := srv.DeleteClient(t.Context(), c.ID); err != nil {
				t.Fatal(err)
			}
			if _, oerr := srv.Authorize(t.Context(), testIP, authParams(c.ID, managedRedirect)); oerr == nil {
				t.Fatal("a deleted client is still known")
			}
			// Its tokens are refused too, without a secret.
			form := refreshForm(c.ID, "oauth_rt_"+strings.Repeat("A", 43))
			if _, oerr := srv.Token(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
				t.Fatalf("refresh of a deleted client: %v", oerr)
			}
		})
	}
}

// Without the option only the server's own formats are looked up.
func TestOwnIDsUnknownByDefault(t *testing.T) {
	t.Parallel()
	st := oauth.NewMemoryStore[grantPayload]()
	err := st.InsertClient(t.Context(), oauth.Client{ID: "app_1", Managed: true, RedirectURIs: []string{managedRedirect}})
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := newManagedEnv(t, st)
	if _, oerr := srv.Authorize(t.Context(), testIP, authParams("app_1", managedRedirect)); oerr == nil {
		t.Fatal("known")
	}
	if _, err := srv.RotateClientSecret(t.Context(), "app_1", 0); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("rotate: %v", err)
	}
	if err := srv.DeleteClient(t.Context(), "app_1"); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("delete: %v", err)
	}
}

func TestClientIDGeneratorErrors(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	gen := func(id string, err error) oauth.Option {
		return oauth.WithClientIDs(func(s string) bool { return s != "other" }, func() (string, error) { return id, err })
	}
	tests := []struct {
		name string
		opts []oauth.Option
		want error
	}{
		{"error", []oauth.Option{gen("", broken)}, broken},
		{"empty", []oauth.Option{gen("", nil)}, oauth.ErrInvalidOption},
		{"too long", []oauth.Option{gen(strings.Repeat("a", 1025), nil)}, oauth.ErrInvalidOption},
		{"not printable", []oauth.Option{gen("app\n", nil)}, oauth.ErrInvalidOption},
		{"not accepted", []oauth.Option{gen("other", nil)}, oauth.ErrInvalidOption},
		{"static", []oauth.Option{gen("fixed", nil), oauth.WithStaticClients(oauth.StaticClient{ID: "fixed", RedirectURIs: []string{managedRedirect}})}, oauth.ErrInvalidOption},
		{"server format", []oauth.Option{gen("oauth_cl_"+strings.Repeat("A", 43), nil)}, oauth.ErrInvalidOption},
		{"taken", []oauth.Option{gen("app_1", nil)}, oauth.ErrClientExists},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := oauth.NewMemoryStore[grantPayload]()
			if err := st.InsertClient(t.Context(), oauth.Client{ID: "app_1"}); err != nil {
				t.Fatal(err)
			}
			srv, _ := newManagedEnv(t, st, tc.opts...)
			if _, _, err := srv.CreateClient(t.Context(), managedInput(), false); !errors.Is(err, tc.want) {
				t.Fatalf("CreateClient = %v, want %v", err, tc.want)
			}
		})
	}
	_, err := oauth.New(oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer(testIssuer),
		oauth.WithClientIDs(nil, func() (string, error) { return "app_1", nil }))
	if !errors.Is(err, oauth.ErrInvalidOption) {
		t.Fatalf("New with a generator only: %v", err)
	}
}

// tracingStore counts the steps of client authentication.
type tracingStore struct {
	*ratelimit.MemoryStore

	steps *[]string
}

func (s tracingStore) Get(ctx context.Context, key string) (ratelimit.BackoffState, bool, error) {
	*s.steps = append(*s.steps, "get")
	return s.MemoryStore.Get(ctx, key)
}

func (s tracingStore) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	*s.steps = append(*s.steps, "update")
	return s.MemoryStore.Update(ctx, key, u)
}

type tracingHasher struct {
	token.Hasher

	steps *[]string
}

func (h tracingHasher) Digests(raw string) ([][]byte, error) {
	*h.steps = append(*h.steps, "digest")
	return h.Hasher.Digests(raw)
}

type tracingClients struct {
	*oauth.MemoryStore[grantPayload]

	steps *[]string
}

func (s tracingClients) Client(ctx context.Context, id string) (oauth.Client, error) {
	*s.steps = append(*s.steps, "client")
	return s.MemoryStore.Client(ctx, id)
}

// An unknown ID, and a secret for a public client, take the steps of a wrong
// secret.
func TestUnknownClientCostsAWrongSecret(t *testing.T) {
	t.Parallel()
	var steps []string
	st := tracingClients{oauth.NewMemoryStore[grantPayload](), &steps}
	srv, _ := newManagedEnv(t, st, appIDs(),
		oauth.WithStaticClients(oauth.StaticClient{ID: "app_static", RedirectURIs: []string{managedRedirect}}),
		oauth.WithHasher(tracingHasher{token.NewSHA256("oauth"), &steps}),
		oauth.WithLimits(oauth.Limits{ClientAuth: ratelimit.NewBackoff(
			tracingStore{&ratelimit.MemoryStore{}, &steps}, ratelimit.WithFree(100))}))
	confidential, _ := create(t, srv, managedInput(), true)
	public, _ := create(t, srv, managedInput(), false)

	run := func(id string) []string {
		steps = nil
		form := revokeForm(id, "x")
		form.Set("client_secret", "wrong")
		if oerr := srv.Revoke(t.Context(), testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
			t.Fatalf("%s: %v", id, oerr)
		}
		return steps
	}
	want := run(confidential.ID)
	for _, id := range []string{"app_missing", public.ID, "app_static"} {
		if got := run(id); !slices.Equal(got, want) {
			t.Errorf("%s: steps %v, a wrong secret takes %v", id, got, want)
		}
	}
}

func TestClientAuthPerAddress(t *testing.T) {
	t.Parallel()
	const attacker, owner = "192.0.2.66", "198.51.100.7"
	for name, tc := range map[string]struct {
		opts   []oauth.Option
		locked bool
	}{
		"per client":  {nil, true},
		"per address": {[]oauth.Option{oauth.WithClientAuthPerAddress()}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := newClock()
			srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload](), append(tc.opts, oauth.WithClock(now.Now))...)
			c, secret := create(t, srv, managedInput(), true)
			try := func(ip, secret string) *oauth.Error {
				return srv.Revoke(t.Context(), ip, revokeForm(c.ID, "x"), &oauth.ClientAuth{ID: c.ID, Secret: secret})
			}
			for range 10 {
				_ = try(attacker, "wrong")
			}
			if oerr := try(attacker, secret); oerr == nil || oerr.Code != oauth.CodeTemporarilyUnavailable {
				t.Fatalf("the guessing address: %v", oerr)
			}
			oerr := try(owner, secret)
			if locked := oerr != nil; locked != tc.locked {
				t.Fatalf("the right secret from another address: %v", oerr)
			}
		})
	}
}

func TestIDGenerators(t *testing.T) {
	t.Parallel()
	var grants, tokens atomic.Int64
	gen := func(prefix string, n *atomic.Int64) func() (string, error) {
		return func() (string, error) { return prefix + strconv.FormatInt(n.Add(1), 10), nil }
	}
	e := newEnv(t, oauth.WithGrantIDs(gen("grt_", &grants)), oauth.WithTokenIDs(gen("tok_", &tokens)))
	_, resp := e.tokens(t)
	g, err := e.srv.Authenticate(t.Context(), resp.AccessToken)
	if err != nil || g.ID != "grt_1" || tokens.Load() != 2 {
		t.Fatalf("grant = %+v, %v; %d token IDs", g, err, tokens.Load())
	}
}

func TestIDGeneratorErrors(t *testing.T) {
	t.Parallel()
	broken := func() (string, error) { return "", errors.New("broken") }
	empty := func() (string, error) { return "", nil }
	for name, gen := range map[string]func() (string, error){"error": broken, "empty": empty} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, oauth.WithGrantIDs(gen))
			handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(e.register(t), testRedirect))
			if oerr != nil {
				t.Fatal(oerr)
			}
			if _, err := e.srv.Decide(t.Context(), handle, "user-1", true, grantPayload{}); err == nil {
				t.Fatal("decided without a grant ID")
			}

			e = newEnv(t, oauth.WithTokenIDs(gen))
			id := e.register(t)
			q := e.approve(t, id, testRedirect)
			_, oerr = e.srv.Token(t.Context(), testIP, codeForm(id, q.Get("code"), testRedirect, testVerifier), nil)
			if oerr == nil || oerr.Code != oauth.CodeServerError {
				t.Fatalf("Token = %v", oerr)
			}
		})
	}
}

// Junk IDs from an address do not lock a confidential client out from it.
func TestUnknownIDsDoNotLockOutClients(t *testing.T) {
	t.Parallel()
	now := newClock()
	srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload](), appIDs(), oauth.WithClock(now.Now),
		oauth.WithStaticClients(oauth.StaticClient{ID: "fixed", RedirectURIs: []string{managedRedirect}}))
	c, secret := create(t, srv, managedInput(), true)
	public, _ := create(t, srv, managedInput(), false)
	try := func(id, secret string) *oauth.Error {
		return srv.Revoke(t.Context(), testIP, revokeForm(id, "x"), &oauth.ClientAuth{ID: id, Secret: secret})
	}
	ids := []string{"app_missing", "oauth_cl_" + strings.Repeat("A", 43), public.ID, "fixed", "nothing"}
	var last *oauth.Error
	for i := range 20 {
		last = try(ids[i%len(ids)], "wrong")
	}
	if last == nil || last.Code != oauth.CodeTemporarilyUnavailable {
		t.Fatalf("junk is not throttled: %v", last)
	}
	if oerr := try(c.ID, secret); oerr != nil {
		t.Fatalf("the right secret: %v", oerr)
	}
}

// A public self-registered client evicted during consent still exchanges its
// code: its ID says it has no secret, so no record is needed.
func TestEvictedPublicClientExchangesItsCode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithDCR(1))
	id := e.register(t)
	handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	e.register(t) // evicts id
	loc, err := e.srv.Decide(t.Context(), handle, "user-1", true, grantPayload{})
	if err != nil {
		t.Fatal(err)
	}
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(id, codeFrom(t, loc), testRedirect, testVerifier), nil); oerr != nil {
		t.Fatalf("exchange: %v", oerr)
	}
}

// An accepted URL ID without a record gets no tokens, also with metadata
// documents on.
func TestAcceptedURLIDWithoutRecordFailsClosed(t *testing.T) {
	t.Parallel()
	const id, secret = "https://app.example/client", "an-imported-secret" //nolint:gosec // a test value
	digest, err := token.NewSHA256("oauth").Digest(secret)
	if err != nil {
		t.Fatal(err)
	}
	st := oauth.NewMemoryStore[grantPayload]()
	err = st.InsertClient(t.Context(), oauth.Client{ID: id, Managed: true, SecretDigest: digest, RedirectURIs: []string{managedRedirect}})
	if err != nil {
		t.Fatal(err)
	}
	accept := oauth.WithClientIDs(func(s string) bool { return s == id }, nil)
	off, _ := newManagedEnv(t, st, accept)
	_, code := approve(t, off, id, managedRedirect)
	form := tokenForm(id, code, managedRedirect)
	form.Set("client_secret", secret)
	resp, oerr := off.Token(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	// Removed from the store without revoking its grants.
	if err := st.DeleteClient(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	on, _ := newManagedEnv(t, st, accept, oauth.WithMetadataDocuments(netpolicy.Policy{}))
	_, oerr = on.Token(t.Context(), testIP, refreshForm(id, resp.RefreshToken), nil)
	if oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("refresh without a secret: %v", oerr)
	}
}

// accept must not admit the URL of a document client: a confidential record
// under it asks for its secret, although authorization uses the document.
func TestAcceptedDocumentURLWithRecord(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	id := ms.URL + "/client.json"
	ms.set("/client.json", jsonDoc(`{"client_id":"`+id+`","redirect_uris":["`+managedRedirect+`"]}`))
	st := oauth.NewMemoryStore[grantPayload]()
	err := st.InsertClient(t.Context(), oauth.Client{ID: id, Managed: true, SecretDigest: make([]byte, 32), RedirectURIs: []string{managedRedirect}})
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := newManagedEnv(t, st, oauth.WithMetadataDocuments(ms.policy()),
		oauth.WithClientIDs(func(s string) bool { return s == id }, nil))
	_, code := approve(t, srv, id, managedRedirect)
	_, oerr := srv.Token(t.Context(), testIP, tokenForm(id, code, managedRedirect), nil)
	if oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("exchange: %v", oerr)
	}
}

func TestRepeatedGrantID(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithGrantIDs(func() (string, error) { return "grt_1", nil }))
	id := e.register(t)
	_, resp := func() (string, *oauth.TokenResponse) {
		code := e.approve(t, id, testRedirect).Get("code")
		resp, oerr := e.srv.Token(t.Context(), testIP, codeForm(id, code, testRedirect, testVerifier), nil)
		if oerr != nil {
			t.Fatal(oerr)
		}
		return code, resp
	}()
	handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	if _, err := e.srv.Decide(t.Context(), handle, "user-2", true, grantPayload{}); err == nil {
		t.Fatal("a grant was replaced")
	}
	g, err := e.srv.Authenticate(t.Context(), resp.AccessToken)
	if err != nil || g.UserID != "user-1" {
		t.Fatalf("grant = %+v, %v", g, err)
	}
}

// A record with a digest is confidential, and says so without it.
func TestDigestOnlyClients(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]oauth.Client{
		"current": {ID: "app_1", SecretDigest: make([]byte, 32)},
		"old":     {ID: "app_1", AuthMethod: "none", OldSecretDigest: make([]byte, 32)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := oauth.NewMemoryStore[grantPayload]()
			if err := st.InsertClient(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			srv, _ := newManagedEnv(t, st, appIDs())
			got, err := srv.FindClient(t.Context(), c.ID)
			if err != nil || !got.Confidential() {
				t.Fatalf("FindClient = %+v, %v", got, err)
			}
			oerr := srv.Revoke(t.Context(), testIP, revokeForm(c.ID, "x"), nil)
			if oerr == nil || oerr.Code != oauth.CodeInvalidClient {
				t.Fatalf("without a secret: %v", oerr)
			}
		})
	}
}

// accept only gets IDs of 1 to 1024 bytes.
func TestClientIDLengthBeforeAccept(t *testing.T) {
	t.Parallel()
	srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload](), oauth.WithClientIDs(func(id string) bool {
		if len(id) < 1 || len(id) > 1024 {
			t.Errorf("accept got %d bytes", len(id))
		}
		return true
	}, nil))
	for _, id := range []string{"", strings.Repeat("a", 1025)} {
		_, _ = srv.RotateClientSecret(t.Context(), id, 0)
		_, _ = srv.UpdateClient(t.Context(), id, managedInput())
		_ = srv.DeleteClient(t.Context(), id)
	}
}
