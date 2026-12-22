package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

const managedRedirect = "https://app.example/cb"

func managedInput() oauth.ManagedClient {
	return oauth.ManagedClient{Name: "App", URI: "https://app.example/", RedirectURIs: []string{managedRedirect}, Scopes: []string{"read", "write"}}
}

// newManagedEnv is a server with managed clients and without dynamic
// registration.
func newManagedEnv(t *testing.T, st oauth.Store[grantPayload], opts ...oauth.Option) (*oauth.Server[grantPayload], *[]oauth.Event) {
	t.Helper()
	events := &[]oauth.Event{}
	srv, err := oauth.New(st, append([]oauth.Option{
		oauth.WithIssuer("https://auth.example.com"), oauth.WithManagedClients(), oauth.WithoutMetadataDocuments(),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}),
		oauth.WithAudit(func(_ context.Context, e oauth.Event) { *events = append(*events, e) }),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, events
}

func create(t *testing.T, srv *oauth.Server[grantPayload], in oauth.ManagedClient, confidential bool) (oauth.Client, string) {
	t.Helper()
	c, secret, err := srv.CreateClient(t.Context(), in, confidential)
	if err != nil {
		t.Fatal(err)
	}
	return c, secret
}

func assertRedacted(t *testing.T, c oauth.Client) {
	t.Helper()
	if c.SecretDigest != nil || c.OldSecretDigest != nil {
		t.Fatalf("a returned client carries a digest: %+v", c)
	}
}

func authParams(id, redirect string) oauth.AuthorizeParams {
	return oauth.AuthorizeParams{
		ResponseType: "code", ClientID: id, RedirectURI: redirect, Scope: "read",
		CodeChallenge: challenge(testVerifier), CodeChallengeMethod: "S256",
	}
}

func tokenForm(id, code, redirect string) url.Values {
	return codeForm(id, code, redirect, testVerifier)
}

func revokeForm(id, tok string) url.Values { return url.Values{"client_id": {id}, "token": {tok}} }

func codeFrom(t *testing.T, loc string) string {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("code")
}

// approve authorizes and approves a request and returns the code.
func approve(t *testing.T, srv *oauth.Server[grantPayload], id, redirect string) (handle, code string) {
	t.Helper()
	p := authParams(id, redirect)
	handle, oerr := srv.Authorize(t.Context(), testIP, p)
	if oerr != nil {
		t.Fatalf("authorize: %v", oerr)
	}
	loc, err := srv.Decide(t.Context(), handle, "user-1", true, grantPayload{})
	if err != nil {
		t.Fatal(err)
	}
	return handle, codeFrom(t, loc)
}

func TestManagedClientFlow(t *testing.T) {
	t.Parallel()
	for name, confidential := range map[string]bool{"public": false, "confidential": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			srv, events := newManagedEnv(t, oauth.NewMemoryStore[grantPayload]())
			c, secret := create(t, srv, managedInput(), confidential)
			assertRedacted(t, c)
			if !c.Managed || c.Confidential() != confidential || (secret != "") != confidential {
				t.Fatalf("client = %+v, secret length %d", c, len(secret))
			}
			var basic *oauth.ClientAuth
			if confidential {
				basic = &oauth.ClientAuth{ID: c.ID, Secret: secret}
			}
			handle, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect))
			if oerr != nil {
				t.Fatal(oerr)
			}
			req, err := srv.Request(ctx, handle)
			if err != nil || req.ClientSource != oauth.SourceManaged || req.ClientName != "App" {
				t.Fatalf("Request = %+v, %v", req, err)
			}
			loc, err := srv.Decide(ctx, handle, "user-1", true, grantPayload{})
			if err != nil {
				t.Fatal(err)
			}
			form := tokenForm(c.ID, codeFrom(t, loc), managedRedirect)
			if confidential {
				if _, oerr := srv.Token(ctx, testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
					t.Fatalf("token without the secret: %v", oerr)
				}
			}
			res, oerr := srv.Token(ctx, testIP, form, basic)
			if oerr != nil {
				t.Fatal(oerr)
			}
			res, oerr = srv.Token(ctx, testIP, refreshForm(c.ID, res.RefreshToken), basic)
			if oerr != nil {
				t.Fatal(oerr)
			}
			if oerr := srv.Revoke(ctx, testIP, revokeForm(c.ID, res.RefreshToken), basic); oerr != nil {
				t.Fatal(oerr)
			}
			if _, err := srv.Authenticate(ctx, res.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
				t.Fatalf("revoked token: %v", err)
			}
			got, err := srv.FindClient(ctx, c.ID)
			if err != nil || got.LastUsedAt.IsZero() {
				t.Fatalf("FindClient = %+v, %v; want it marked used", got, err)
			}
			assertRedacted(t, got)
			for _, e := range *events {
				if secret != "" && strings.Contains(fmt.Sprintf("%+v", e), secret) {
					t.Fatalf("event holds the secret: %+v", e)
				}
			}
			if !slices.ContainsFunc(*events, func(e oauth.Event) bool { return e.Type == oauth.EventClientCreated && e.ClientID == c.ID }) {
				t.Fatal("no client_created event")
			}
		})
	}
}

func TestManagedClientsWithoutDCR(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := oauth.NewMemoryStore[grantPayload]()
	old, err := oauth.New(st, oauth.WithIssuer("https://auth.example.com"), oauth.WithDCR(0))
	if err != nil {
		t.Fatal(err)
	}
	reg, oerr := old.Register(ctx, testIP, oauth.Registration{RedirectURIs: []string{managedRedirect}})
	if oerr != nil {
		t.Fatal(oerr)
	}
	srv, _ := newManagedEnv(t, st)
	rec := do(srv.Handler(), http.MethodPost, "/oauth/register", "application/json", "{}")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("register = %d, want 404", rec.Code)
	}
	if _, oerr := srv.Authorize(ctx, testIP, authParams(reg.ClientID, managedRedirect)); oerr == nil {
		t.Fatal("a client that registered earlier is known")
	}
	m := srv.Metadata()
	if m.RegistrationEndpoint != "" || !slices.Contains(m.TokenEndpointAuthMethodsSupported, "client_secret_basic") ||
		!slices.Contains(m.RevocationEndpointAuthMethods, "client_secret_post") {
		t.Fatalf("metadata = %+v", m)
	}
	// Self-registered clients cannot be managed.
	if _, err := srv.UpdateClient(ctx, reg.ClientID, managedInput()); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("UpdateClient = %v", err)
	}
	if err := srv.DeleteClient(ctx, reg.ClientID); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("DeleteClient = %v", err)
	}
	for _, id := range []string{"", "nope", "oauth_cl_nope"} {
		if err := srv.DeleteClient(ctx, id); !errors.Is(err, oauth.ErrNotFound) {
			t.Fatalf("DeleteClient(%q) = %v", id, err)
		}
	}
	// A managed client is unknown once the option is off, even with DCR.
	c, _ := create(t, srv, managedInput(), false)
	if _, oerr := old.Authorize(ctx, testIP, authParams(c.ID, managedRedirect)); oerr == nil {
		t.Fatal("a managed client is known without WithManagedClients")
	}
	yes, no := true, false
	for filter, want := range map[*bool]string{&yes: c.ID, &no: reg.ClientID} {
		got, err := srv.FindClients(ctx, oauth.ClientFilter{Managed: filter})
		if err != nil || len(got) != 1 || got[0].ID != want {
			t.Fatalf("FindClients(%v) = %+v, %v", *filter, got, err)
		}
		assertRedacted(t, got[0])
	}
}

func TestManagedClientsNeverEvicted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload](), oauth.WithDCR(1))
	unused, _ := create(t, srv, managedInput(), false)
	used, _ := create(t, srv, managedInput(), true)
	approve(t, srv, used.ID, managedRedirect)
	for range 4 {
		if _, oerr := srv.Register(ctx, testIP, oauth.Registration{RedirectURIs: []string{managedRedirect}}); oerr != nil {
			t.Fatal(oerr)
		}
	}
	for _, id := range []string{unused.ID, used.ID} {
		if _, err := srv.FindClient(ctx, id); err != nil {
			t.Fatalf("managed client evicted: %v", err)
		}
	}
}

func TestUpdateClient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := oauth.NewMemoryStore[grantPayload]()
	srv, _ := newManagedEnv(t, st)
	c, secret := create(t, srv, managedInput(), true)
	if _, err := srv.RotateClientSecret(ctx, c.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	before, err := st.Client(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := srv.UpdateClient(ctx, c.ID, oauth.ManagedClient{Name: "New", RedirectURIs: []string{"https://app.example/new"}, NoRefresh: true})
	if err != nil {
		t.Fatal(err)
	}
	assertRedacted(t, got)
	if got.Name != "New" || got.URI != "" || got.Scopes != nil || !got.NoRefresh || !got.Confidential() {
		t.Fatalf("updated = %+v", got)
	}
	after, err := st.Client(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(after.SecretDigest, before.SecretDigest) || !slices.Equal(after.OldSecretDigest, before.OldSecretDigest) || secret == "" {
		t.Fatal("an update changed the secrets")
	}
	if _, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect)); oerr == nil {
		t.Fatal("the removed redirect URI is accepted")
	}
}

func TestManagedClientValidation(t *testing.T) {
	t.Parallel()
	srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload](), oauth.WithRedirectHosts("app.example"))
	c, _ := create(t, srv, managedInput(), false)
	for name, tc := range map[string]struct {
		edit     func(*oauth.ManagedClient)
		redirect bool
	}{
		"no redirect":   {func(in *oauth.ManagedClient) { in.RedirectURIs = nil }, true},
		"host":          {func(in *oauth.ManagedClient) { in.RedirectURIs = []string{"https://other.example/cb"} }, true},
		"localhost":     {func(in *oauth.ManagedClient) { in.RedirectURIs = []string{"http://localhost/cb"} }, true},
		"name":          {func(in *oauth.ManagedClient) { in.Name = "a\nb" }, false},
		"uri":           {func(in *oauth.ManagedClient) { in.URI = "http://app.example/" }, false},
		"unknown scope": {func(in *oauth.ManagedClient) { in.Scopes = []string{"admin"} }, false},
	} {
		in := managedInput()
		tc.edit(&in)
		_, _, errCreate := srv.CreateClient(t.Context(), in, false)
		_, errUpdate := srv.UpdateClient(t.Context(), c.ID, in)
		for _, err := range []error{errCreate, errUpdate} {
			if !errors.Is(err, oauth.ErrInvalidOption) || errors.Is(err, oauth.ErrInvalidRedirectURI) != tc.redirect {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	}
}

func TestManagedLocalhostRedirect(t *testing.T) {
	t.Parallel()
	in := oauth.ManagedClient{RedirectURIs: []string{"http://localhost/cb"}}
	st := oauth.NewMemoryStore[grantPayload]()
	on, _ := newManagedEnv(t, st, oauth.WithLocalhostRedirects())
	c, _ := create(t, on, in, false)
	approve(t, on, c.ID, "http://localhost:4567/cb")
	off, _ := newManagedEnv(t, st)
	for _, uri := range []string{"http://localhost/cb", "http://localhost:4567/cb"} {
		if _, oerr := off.Authorize(t.Context(), testIP, authParams(c.ID, uri)); oerr == nil {
			t.Fatalf("%s accepted without WithLocalhostRedirects", uri)
		}
	}
}

// deletingStore runs a hook right before or after storing a grant, to delete
// or change a client in the middle of a decision.
type deletingStore struct {
	*oauth.MemoryStore[grantPayload]

	onPutGrant func()
	failRevoke bool
}

func (s *deletingStore) PutGrant(ctx context.Context, g oauth.Grant[grantPayload]) error {
	if s.onPutGrant != nil {
		s.onPutGrant()
	}
	return s.MemoryStore.PutGrant(ctx, g)
}

func (s *deletingStore) RevokeGrants(ctx context.Context, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	if s.failRevoke {
		return nil, errStore
	}
	return s.MemoryStore.RevokeGrants(ctx, sel, reason, at)
}

func TestDeleteClient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := oauth.NewMemoryStore[grantPayload]()
	srv, events := newManagedEnv(t, st)
	c, secret := create(t, srv, managedInput(), true)
	auth := &oauth.ClientAuth{ID: c.ID, Secret: secret}
	_, code := approve(t, srv, c.ID, managedRedirect)
	res, oerr := srv.Token(ctx, testIP, tokenForm(c.ID, code, managedRedirect), auth)
	if oerr != nil {
		t.Fatal(oerr)
	}
	_, unused := approve(t, srv, c.ID, managedRedirect)
	pending, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	if err := srv.DeleteClient(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Authenticate(ctx, res.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("access token: %v", err)
	}
	for _, form := range []struct{ name, grant string }{{"code", unused}, {"refresh", res.RefreshToken}} {
		f := refreshForm(c.ID, form.grant)
		if form.name == "code" {
			f = tokenForm(c.ID, form.grant, managedRedirect)
		}
		if _, oerr := srv.Token(ctx, testIP, f, auth); oerr == nil {
			t.Fatalf("%s of a deleted client works", form.name)
		}
	}
	if _, err := srv.Decide(ctx, pending, "user-1", true, grantPayload{}); !errors.Is(err, oauth.ErrUnknownRequest) {
		t.Fatalf("decide after delete: %v", err)
	}
	grants, err := srv.FindGrants(ctx, oauth.GrantFilter{ClientID: c.ID})
	if err != nil || len(grants) != 2 {
		t.Fatalf("grants = %+v, %v; want the two made before the delete", grants, err)
	}
	for _, g := range grants {
		if g.RevokeReason != oauth.RevokedClientDeleted || g.RevokedAt.IsZero() {
			t.Fatalf("grant = %+v", g)
		}
	}
	var revoked, deleted int
	for _, e := range *events {
		switch {
		case e.Type == oauth.EventRevoked && e.Reason == oauth.RevokedClientDeleted:
			revoked++
		case e.Type == oauth.EventClientDeleted && e.ClientID == c.ID:
			deleted++
		}
	}
	if revoked != 2 || deleted != 1 {
		t.Fatalf("events: %d revoked, %d deleted", revoked, deleted)
	}
}

// A client deleted, or changed, while the decision is being made leaves no
// usable grant, and only a deleted one is recorded as such.
func TestDecideRacingChange(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(ctx context.Context, srv *oauth.Server[grantPayload], id string) error
		reason string
	}{
		"deleted": {deleteClient, oauth.RevokedClientDeleted},
		"redirect removed": {func(ctx context.Context, srv *oauth.Server[grantPayload], id string) error {
			in := managedInput()
			in.RedirectURIs = []string{"https://app.example/new"}
			_, err := srv.UpdateClient(ctx, id, in)
			return err
		}, ""},
		"scope removed": {func(ctx context.Context, srv *oauth.Server[grantPayload], id string) error {
			in := managedInput()
			in.Scopes = []string{"write"}
			_, err := srv.UpdateClient(ctx, id, in)
			return err
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := &deletingStore{MemoryStore: oauth.NewMemoryStore[grantPayload]()}
			srv, _ := newManagedEnv(t, st)
			c, _ := create(t, srv, managedInput(), false)
			handle, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect))
			if oerr != nil {
				t.Fatal(oerr)
			}
			st.onPutGrant = func() {
				if err := tc.change(ctx, srv, c.ID); err != nil {
					t.Error(err)
				}
			}
			if loc, err := srv.Decide(ctx, handle, "user-1", true, grantPayload{}); !errors.Is(err, oauth.ErrUnknownRequest) || loc != "" {
				t.Fatalf("Decide = %q, %v", loc, err)
			}
			grants, err := srv.FindGrants(ctx, oauth.GrantFilter{})
			if err != nil || len(grants) != 1 || grants[0].RevokedAt.IsZero() || grants[0].RevokeReason != tc.reason {
				t.Fatalf("grants = %+v, %v; want one revoked with reason %q", grants, err, tc.reason)
			}
		})
	}
}

func TestDecideRevokeFailsAfterDelete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := &deletingStore{MemoryStore: oauth.NewMemoryStore[grantPayload]()}
	srv, _ := newManagedEnv(t, st)
	c, _ := create(t, srv, managedInput(), false)
	handle, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	st.onPutGrant = func() {
		if err := srv.DeleteClient(ctx, c.ID); err != nil {
			t.Error(err)
		}
		st.failRevoke = true
	}
	loc, err := srv.Decide(ctx, handle, "user-1", true, grantPayload{})
	if !errors.Is(err, oauth.ErrUnknownRequest) || !errors.Is(err, errStore) || loc != "" {
		t.Fatalf("Decide = %q, %v", loc, err)
	}
}

// The consent page and the decision follow the client as it is now.
func TestConsentAfterClientChange(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		scope   string // requested
		limit   []string
		change  func(*oauth.ManagedClient)
		remove  bool
		refused bool
	}{
		"deleted":             {scope: "read", remove: true, refused: true},
		"redirect removed":    {scope: "read", change: func(in *oauth.ManagedClient) { in.RedirectURIs = []string{"https://app.example/new"} }, refused: true},
		"scope removed":       {scope: "read write", change: func(in *oauth.ManagedClient) { in.Scopes = []string{"read"} }, refused: true},
		"other scope removed": {scope: "read", change: func(in *oauth.ManagedClient) { in.Scopes = []string{"read"} }},
		"limit lifted":        {scope: "read", change: func(in *oauth.ManagedClient) { in.Scopes = nil }},
		"limited without scopes": {
			limit: []string{}, change: func(in *oauth.ManagedClient) { in.Scopes = []string{"read"} }, refused: true,
		},
		"refresh turned off": {scope: "read", change: func(in *oauth.ManagedClient) { in.NoRefresh = true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload]())
			in := managedInput()
			if tc.limit != nil {
				in.Scopes = tc.limit
			}
			c, _ := create(t, srv, in, false)
			p := authParams(c.ID, managedRedirect)
			p.Scope = tc.scope
			handle, oerr := srv.Authorize(ctx, testIP, p)
			if oerr != nil {
				t.Fatal(oerr)
			}
			if tc.remove {
				if err := srv.DeleteClient(ctx, c.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				tc.change(&in)
				if _, err := srv.UpdateClient(ctx, c.ID, in); err != nil {
					t.Fatal(err)
				}
			}
			var want error
			if tc.refused {
				want = oauth.ErrUnknownRequest
			}
			if _, err := srv.Request(ctx, handle); !errors.Is(err, want) {
				t.Fatalf("Request = %v, want %v", err, want)
			}
			loc, err := srv.Decide(ctx, handle, "user-1", true, grantPayload{})
			if !errors.Is(err, want) || (loc == "") != tc.refused {
				t.Fatalf("Decide = %q, %v, want %v", loc, err, want)
			}
			if tc.refused {
				return
			}
			res, oerr := srv.Token(ctx, testIP, tokenForm(c.ID, codeFrom(t, loc), managedRedirect), nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			if (res.RefreshToken == "") != in.NoRefresh {
				t.Fatalf("refresh token of length %d with NoRefresh %t", len(res.RefreshToken), in.NoRefresh)
			}
		})
	}
}

// hangUpStore cancels the caller's context once the client is deleted.
type hangUpStore struct {
	*oauth.MemoryStore[grantPayload]

	cancel context.CancelFunc
}

func (s *hangUpStore) DeleteClient(ctx context.Context, id string) error {
	err := s.MemoryStore.DeleteClient(ctx, id)
	s.cancel()
	return err
}

func TestDeleteClientCallerHangsUp(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st := &hangUpStore{MemoryStore: oauth.NewMemoryStore[grantPayload](), cancel: cancel}
	srv, _ := newManagedEnv(t, st)
	c, _ := create(t, srv, managedInput(), false)
	if err := srv.DeleteClient(ctx, c.ID); err != nil {
		t.Fatalf("DeleteClient = %v, want the late grants revoked all the same", err)
	}
}

func TestDecideRemovedRedirect(t *testing.T) {
	t.Parallel()
	for name, approved := range map[string]bool{"approve": true, "deny": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			srv, _ := newManagedEnv(t, oauth.NewMemoryStore[grantPayload]())
			c, _ := create(t, srv, managedInput(), false)
			handle, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect))
			if oerr != nil {
				t.Fatal(oerr)
			}
			in := managedInput()
			in.RedirectURIs = []string{"https://app.example/new"}
			if _, err := srv.UpdateClient(ctx, c.ID, in); err != nil {
				t.Fatal(err)
			}
			loc, err := srv.Decide(ctx, handle, "user-1", approved, grantPayload{})
			if !errors.Is(err, oauth.ErrUnknownRequest) || loc != "" {
				t.Fatalf("Decide = %q, %v", loc, err)
			}
		})
	}
}

func TestManagedClientsTx(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := &txDB{MemoryStore: oauth.NewMemoryStore[grantPayload](), t: t}
	srv, events := newManagedEnv(t, db, oauth.WithTransactor(db.run), oauth.WithAuditTx(db.auditTx))
	c, _ := create(t, srv, managedInput(), false)
	if _, err := srv.UpdateClient(ctx, c.ID, managedInput()); err != nil {
		t.Fatal(err)
	}
	_, code := approve(t, srv, c.ID, managedRedirect)
	res, oerr := srv.Token(ctx, testIP, tokenForm(c.ID, code, managedRedirect), nil)
	if oerr != nil {
		t.Fatal(oerr)
	}

	// A failing audit hook rolls the whole delete back.
	db.set(func() { db.fail = "audit" })
	before := db.transactions()
	if err := srv.DeleteClient(ctx, c.ID); !errors.Is(err, errStore) {
		t.Fatalf("DeleteClient = %v", err)
	}
	db.set(func() { db.fail = "" })
	if _, err := srv.Authenticate(ctx, res.AccessToken); err != nil {
		t.Fatalf("a rolled back delete revoked the grant: %v", err)
	}
	if err := srv.DeleteClient(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if n := db.transactions() - before; n != 2 {
		t.Fatalf("%d transactions for two deletes", n)
	}
	want := []oauth.EventType{oauth.EventClientCreated, oauth.EventClientUpdated, oauth.EventApproved, oauth.EventTokenIssued, oauth.EventRevoked, oauth.EventClientDeleted}
	if got := db.audited(); !slices.Equal(got, want) {
		t.Fatalf("audited = %v, want %v", got, want)
	}
	for _, e := range *events {
		if e.Type != oauth.EventAuthorize {
			t.Fatalf("event given to WithAudit: %+v", e)
		}
	}

	// A failing audit hook rolls back a create and an update.
	kept, _ := create(t, srv, managedInput(), false)
	other := managedInput()
	other.Name = "Other"
	before = db.transactions()
	db.set(func() { db.fail = "audit" })
	if made, secret, err := srv.CreateClient(ctx, other, true); !errors.Is(err, errStore) || made.ID != "" || secret != "" {
		t.Fatalf("CreateClient = %+v, %v", made, err)
	}
	if _, err := srv.UpdateClient(ctx, kept.ID, other); !errors.Is(err, errStore) {
		t.Fatalf("UpdateClient = %v", err)
	}
	db.set(func() { db.fail = "" })
	clients, err := srv.FindClients(ctx, oauth.ClientFilter{})
	if err != nil || len(clients) != 1 || clients[0].Name != kept.Name {
		t.Fatalf("clients after rolled back changes = %+v, %v", clients, err)
	}
	if n := db.transactions() - before; n != 2 {
		t.Fatalf("%d transactions for two changes", n)
	}

	// So does a failure of the second revoke of a delete.
	_, code = approve(t, srv, kept.ID, managedRedirect)
	res, oerr = srv.Token(ctx, testIP, tokenForm(kept.ID, code, managedRedirect), nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	var revokes int
	db.set(func() {
		db.call = func(method string) {
			if method != "RevokeGrantTx" {
				return
			}
			if revokes++; revokes == 2 {
				db.set(func() { db.fail = method })
			}
		}
	})
	if err := srv.DeleteClient(ctx, kept.ID); !errors.Is(err, errStore) || revokes != 2 {
		t.Fatalf("DeleteClient = %v after %d revokes", err, revokes)
	}
	db.set(func() { db.fail, db.call = "", nil })
	if _, err := srv.FindClient(ctx, kept.ID); err != nil {
		t.Fatalf("the client after a rolled back delete: %v", err)
	}
	if _, err := srv.Authenticate(ctx, res.AccessToken); err != nil {
		t.Fatalf("a rolled back delete revoked the grant: %v", err)
	}

	// The caller's transaction.
	err = db.run(ctx, "oauth.test", func(q oauth.TxQuerier) error {
		made, secret, err := srv.CreateClientTx(ctx, q, managedInput(), true)
		if err != nil {
			return err
		}
		assertRedacted(t, made)
		if secret == "" {
			t.Error("no secret")
		}
		if _, err := srv.UpdateClientTx(ctx, q, made.ID, managedInput()); err != nil {
			return err
		}
		return srv.DeleteClientTx(ctx, q, made.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestManagedClientErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := oauth.NewTxQuerier(nil, nil)
	in := managedInput()

	// Option off.
	off, err := oauth.New(oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer("https://auth.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, errCreate := off.CreateClient(ctx, in, false)
	_, _, errCreateTx := off.CreateClientTx(ctx, q, in, false)
	_, errUpdate := off.UpdateClient(ctx, "x", in)
	_, errUpdateTx := off.UpdateClientTx(ctx, q, "x", in)
	for _, err := range []error{errCreate, errCreateTx, errUpdate, errUpdateTx, off.DeleteClient(ctx, "x"), off.DeleteClientTx(ctx, q, "x")} {
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("option off: %v", err)
		}
	}

	// A store without transactions, secrets or listing.
	plain := struct{ oauth.Store[grantPayload] }{oauth.NewMemoryStore[grantPayload]()}
	srv, err := oauth.New[grantPayload](plain, oauth.WithIssuer("https://auth.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, errCreateTx = srv.CreateClientTx(ctx, q, in, false)
	_, errUpdateTx = srv.UpdateClientTx(ctx, q, "x", in)
	for _, err := range []error{errCreateTx, errUpdateTx, srv.DeleteClientTx(ctx, q, "x")} {
		if !errors.Is(err, oauth.ErrTxUnsupported) {
			t.Errorf("no TxStore: %v", err)
		}
	}
	if _, err := srv.FindClients(ctx, oauth.ClientFilter{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("FindClients: %v", err)
	}
	if _, err := srv.FindClient(ctx, "x"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("FindClient: %v", err)
	}
	noSecrets := struct {
		oauth.Store[grantPayload]
		oauth.ManagedClientStore
		grantMethods
	}{plain.Store, oauth.NewMemoryStore[grantPayload](), oauth.NewMemoryStore[grantPayload]()}
	managed, _ := newManagedEnv(t, noSecrets)
	if _, _, err := managed.CreateClient(ctx, in, true); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("confidential without ClientSecretStore: %v", err)
	}

	for name, st := range map[string]oauth.Store[grantPayload]{
		"no ManagedClientStore": struct {
			oauth.Store[grantPayload]
			grantMethods
		}{plain.Store, oauth.NewMemoryStore[grantPayload]()},
		"no GrantStore": struct {
			oauth.Store[grantPayload]
			oauth.ManagedClientStore
		}{plain.Store, oauth.NewMemoryStore[grantPayload]()},
	} {
		if _, err := oauth.New(st, oauth.WithIssuer("https://auth.example.com"), oauth.WithManagedClients()); !errors.Is(err, oauth.ErrInvalidOption) {
			t.Errorf("%s: New = %v", name, err)
		}
	}
}

// grantMethods are the methods a GrantStore adds to a Store.
type grantMethods interface {
	FindGrants(context.Context, oauth.GrantFilter) ([]oauth.Grant[grantPayload], error)
	RevokeGrants(context.Context, oauth.GrantSelector, string, time.Time) ([]oauth.GrantRef, error)
	RevokeGrantsTx(context.Context, oauth.Querier, oauth.GrantSelector, string, time.Time) ([]oauth.GrantRef, error)
	TouchGrant(context.Context, string, time.Time) error
	TouchGrantTx(context.Context, oauth.Querier, string, time.Time) error
}
