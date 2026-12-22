package oauth_test

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// plain hides every optional interface of a store.
type plain struct{ oauth.Store[grantPayload] }

// authorizeScope starts a request for scope and returns its handle.
func (e *env) authorizeScope(tb testing.TB, clientID, scope string) string {
	tb.Helper()
	p := e.params(clientID, testRedirect)
	p.Scope = scope
	handle, oerr := e.srv.Authorize(tb.Context(), testIP, p)
	if oerr != nil {
		tb.Fatalf("Authorize: %v", oerr)
	}
	return handle
}

// grant decides handle with d and exchanges the code.
func (e *env) grant(tb testing.TB, clientID, handle string, d oauth.Decision[grantPayload]) *oauth.TokenResponse {
	tb.Helper()
	d.Approve = true
	if d.UserID == "" {
		d.UserID = "user-1"
	}
	out, err := e.srv.DecideWith(tb.Context(), handle, d)
	if err != nil {
		tb.Fatalf("DecideWith: %v", err)
	}
	u, err := url.Parse(out.RedirectURL)
	if err != nil {
		tb.Fatal(err)
	}
	resp, oerr := e.srv.Token(tb.Context(), testIP, codeForm(clientID, u.Query().Get("code"), testRedirect, testVerifier), nil)
	if oerr != nil {
		tb.Fatalf("Token: %v", oerr)
	}
	return resp
}

func (e *env) authenticate(tb testing.TB, raw string) *oauth.Grant[grantPayload] {
	tb.Helper()
	g, err := e.srv.Authenticate(tb.Context(), raw)
	if err != nil {
		tb.Fatalf("Authenticate: %v", err)
	}
	return g
}

func (e *env) refresh(tb testing.TB, clientID, token, scope string) (*oauth.TokenResponse, *oauth.Error) {
	tb.Helper()
	f := refreshForm(clientID, token)
	if scope != "" {
		f.Set("scope", scope)
	}
	return e.srv.Token(tb.Context(), testIP, f, nil)
}

func TestScopeChoice(t *testing.T) {
	t.Parallel()
	var none []string
	tests := []struct {
		name      string
		requested string
		choice    oauth.ScopeChoice
		want      string
		invalid   bool
	}{
		{"zero value grants all", "read write", oauth.ScopeChoice{}, "read write", false},
		{"subset", "read write", oauth.OnlyScopes("write"), "write", false},
		{"all named, request order kept", "read write", oauth.OnlyScopes("write", "read", "write"), "read write", false},
		{"nil slice never means all", "read write", oauth.OnlyScopes(none...), "", true},
		{"no names", "read", oauth.OnlyScopes(), "", true},
		{"not requested", "read", oauth.OnlyScopes("read", "write"), "", true},
		{"empty name", "read", oauth.OnlyScopes(""), "", true},
		{"two names in one", "read write", oauth.OnlyScopes("read write"), "", true},
		{"none of a request without scopes", "", oauth.OnlyScopes(none...), "", false},
		{"a scope for a request without", "", oauth.OnlyScopes("read"), "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			clientID := e.register(t)
			handle := e.authorizeScope(t, clientID, tt.requested)
			d := oauth.Decision[grantPayload]{UserID: "user-1", Approve: true, Scopes: tt.choice}
			if tt.invalid {
				if _, err := e.srv.DecideWith(t.Context(), handle, d); !errors.Is(err, oauth.ErrScopeChoice) {
					t.Fatalf("err = %v, want ErrScopeChoice", err)
				}
				if _, err := e.srv.Request(t.Context(), handle); err != nil {
					t.Fatalf("the request is not pending: %v", err)
				}
				if gs, _ := e.srv.Grants(t.Context(), "user-1"); len(gs) != 0 {
					t.Fatalf("grants = %v", gs)
				}
				return
			}
			resp := e.grant(t, clientID, handle, d)
			g := e.authenticate(t, resp.AccessToken)
			if resp.Scope != tt.want || len(g.Scopes) != len(strings.Fields(tt.want)) {
				t.Fatalf("scope = %q, grant %v; want %q", resp.Scope, g.Scopes, tt.want)
			}
		})
	}
	t.Run("ignored for a denial", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		handle := e.authorizeScope(t, e.register(t), "read")
		d := oauth.Decision[grantPayload]{UserID: "user-1", Scopes: oauth.OnlyScopes("admin"), GrantTTL: -time.Hour}
		if _, err := e.srv.DecideWith(t.Context(), handle, d); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNarrowedRefresh(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID, tok := e.tokens(t)

	narrow, oerr := e.refresh(t, clientID, tok.RefreshToken, "read")
	if oerr != nil {
		t.Fatal(oerr)
	}
	if g := e.authenticate(t, narrow.AccessToken); narrow.Scope != "read" || !slices.Equal(g.Scopes, []string{"read"}) {
		t.Fatalf("narrowed: %q, %v", narrow.Scope, g.Scopes)
	}
	// The grant keeps its scopes, and so does the earlier access token.
	if g := e.authenticate(t, tok.AccessToken); !slices.Equal(g.Scopes, []string{"read", "write"}) {
		t.Fatalf("earlier token: %v", g.Scopes)
	}
	if _, oerr := e.refresh(t, clientID, narrow.RefreshToken, "read admin"); oerr == nil || oerr.Code != oauth.CodeInvalidScope {
		t.Fatalf("beyond the grant: %v", oerr)
	}
	full, oerr := e.refresh(t, clientID, narrow.RefreshToken, "")
	if oerr != nil {
		t.Fatal(oerr)
	}
	if g := e.authenticate(t, full.AccessToken); full.Scope != "read write" || !slices.Equal(g.Scopes, []string{"read", "write"}) {
		t.Fatalf("full again: %q, %v", full.Scope, g.Scopes)
	}
}

func TestNarrowedRefreshAfterChoice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.register(t)
	tok := e.grant(t, clientID, e.authorizeScope(t, clientID, "read write"), oauth.Decision[grantPayload]{Scopes: oauth.OnlyScopes("read")})
	if _, oerr := e.refresh(t, clientID, tok.RefreshToken, "read write"); oerr == nil || oerr.Code != oauth.CodeInvalidScope {
		t.Fatalf("an unticked scope came back: %v", oerr)
	}
}

func TestNarrowingWithoutGrantStore(t *testing.T) {
	t.Parallel()
	srv, err := oauth.New[grantPayload](plain{oauth.NewMemoryStore[grantPayload]()},
		oauth.WithIssuer(testIssuer), oauth.WithResource(testResource),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}), oauth.WithDCR(0))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{srv: srv}
	clientID, tok := e.tokens(t)
	if _, oerr := e.refresh(t, clientID, tok.RefreshToken, "read"); oerr == nil || oerr.Code != oauth.CodeInvalidScope {
		t.Fatalf("narrowing: %v", oerr)
	}
	if _, oerr := e.refresh(t, clientID, tok.RefreshToken, "write read"); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestIgnoreUnknownScopesAtRefresh(t *testing.T) {
	t.Parallel()
	for name, scope := range map[string]string{"with a known scope": "read write offline_access", "only unknown": "offline_access"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, oauth.WithIgnoreUnknownScopes())
			clientID, tok := e.tokens(t)
			got, oerr := e.refresh(t, clientID, tok.RefreshToken, scope)
			if oerr != nil || got.Scope != "read write" {
				t.Fatalf("%+v, %v", got, oerr)
			}
		})
	}
}

func TestClientScopes(t *testing.T) {
	t.Parallel()
	static := func(scopes ...string) oauth.Option {
		return oauth.WithStaticClients(oauth.StaticClient{ID: "app", Name: "App", RedirectURIs: []string{testRedirect}, Scopes: scopes})
	}
	ignore := oauth.WithIgnoreUnknownScopes()
	tests := []struct {
		name      string
		opts      []oauth.Option
		requested string
		want      []string // nil with refused
		refused   bool
	}{
		{"allowed", []oauth.Option{static("read")}, "read", []string{"read"}, false},
		{"outside the list", []oauth.Option{static("read")}, "read write", nil, true},
		{"outside the list, ignored", []oauth.Option{static("read"), ignore}, "read write", []string{"read"}, false},
		{"limited, none named", []oauth.Option{static("read")}, "", []string{"read"}, false},
		{"limited, all dropped", []oauth.Option{static("read"), ignore}, "write other", []string{"read"}, false},
		{"unlimited, all unknown and ignored", []oauth.Option{static(), ignore}, "other", nil, false},
		{"unlimited, unknown", []oauth.Option{static()}, "other", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tt.opts...)
			p := e.params("app", testRedirect)
			p.Scope = tt.requested
			handle, oerr := e.srv.Authorize(t.Context(), testIP, p)
			if tt.refused {
				if oerr == nil || oerr.Code != oauth.CodeInvalidScope {
					t.Fatalf("err = %v, want invalid_scope", oerr)
				}
				return
			}
			if oerr != nil {
				t.Fatal(oerr)
			}
			resp := e.grant(t, "app", handle, oauth.Decision[grantPayload]{})
			if g := e.authenticate(t, resp.AccessToken); !slices.Equal(g.Scopes, tt.want) {
				t.Fatalf("scopes = %v, want %v", g.Scopes, tt.want)
			}
		})
	}
	t.Run("static client with an unknown scope", func(t *testing.T) {
		t.Parallel()
		_, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer(testIssuer), static("read"))
		if !errors.Is(err, oauth.ErrInvalidOption) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("stored client limited to a scope the server dropped", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		clientID := e.register(t)
		c, err := e.store.Client(t.Context(), clientID)
		if err != nil {
			t.Fatal(err)
		}
		c.Scopes = []string{"gone"}
		if err := e.store.PutClient(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		p := e.params(clientID, testRedirect)
		p.Scope = ""
		if _, oerr := e.srv.Authorize(t.Context(), testIP, p); oerr == nil || oerr.Code != oauth.CodeInvalidScope {
			t.Fatalf("err = %v, want invalid_scope", oerr)
		}
	})
}

func TestRegistrationScope(t *testing.T) {
	t.Parallel()
	register := func(t *testing.T, srv *oauth.Server[grantPayload], scope string) *oauth.Registration {
		t.Helper()
		out, oerr := srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}, Scope: scope})
		if oerr != nil {
			t.Fatal(oerr)
		}
		return out
	}
	t.Run("limits the client", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		id := register(t, e.srv, "read").ClientID
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr == nil || oerr.Code != oauth.CodeInvalidScope {
			t.Fatalf("err = %v, want invalid_scope", oerr)
		}
	})
	t.Run("unknown scopes ignored", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oauth.WithIgnoreUnknownScopes())
		out := register(t, e.srv, "other")
		c, err := e.store.Client(t.Context(), out.ClientID)
		if err != nil || out.Scope != "" || len(c.Scopes) != 0 {
			t.Fatalf("scope %q, client %+v, %v", out.Scope, c, err)
		}
	})
	t.Run("not stored without GrantStore", func(t *testing.T) {
		t.Parallel()
		st := oauth.NewMemoryStore[grantPayload]()
		srv, err := oauth.New[grantPayload](plain{st}, oauth.WithIssuer(testIssuer),
			oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}}), oauth.WithDCR(0))
		if err != nil {
			t.Fatal(err)
		}
		c, err := st.Client(t.Context(), register(t, srv, "read").ClientID)
		if err != nil || len(c.Scopes) != 0 {
			t.Fatalf("client %+v, %v", c, err)
		}
	})
}

func TestGrantWithoutEndDate(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		opts []oauth.Option
		ttl  time.Duration
	}{
		"decision": {nil, oauth.NoExpiry},
		"server":   {[]oauth.Option{oauth.WithTTLs(oauth.TTLs{Grant: oauth.NoExpiry})}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, c.opts...)
			clientID := e.register(t)
			tok := e.grant(t, clientID, e.authorizeScope(t, clientID, "read"), oauth.Decision[grantPayload]{GrantTTL: c.ttl})
			e.clock.Advance(20 * 24 * time.Hour)
			for range 20 { // 400 days, refreshing within the refresh TTL
				var oerr *oauth.Error
				if tok, oerr = e.refresh(t, clientID, tok.RefreshToken, ""); oerr != nil {
					t.Fatal(oerr)
				}
				e.clock.Advance(20 * 24 * time.Hour)
			}
			if err := e.srv.Purge(t.Context()); err != nil {
				t.Fatal(err)
			}
			gs, err := e.srv.FindGrants(t.Context(), oauth.GrantFilter{ActiveAt: e.clock.Now()})
			if err != nil || len(gs) != 1 || !gs[0].ExpiresAt.IsZero() || !gs[0].Active(e.clock.Now()) {
				t.Fatalf("grants = %+v, %v", gs, err)
			}
			// The token TTLs still apply.
			e.clock.Advance(oauth.DefaultRefreshTTL)
			if _, oerr := e.refresh(t, clientID, tok.RefreshToken, ""); oerr == nil {
				t.Fatal("an expired refresh token was accepted")
			}
		})
	}
}

func TestGrantTTL(t *testing.T) {
	t.Parallel()
	t.Run("shorter than the server's", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		clientID := e.register(t)
		tok := e.grant(t, clientID, e.authorizeScope(t, clientID, "read"), oauth.Decision[grantPayload]{GrantTTL: time.Minute})
		if g := e.authenticate(t, tok.AccessToken); !g.ExpiresAt.Equal(e.clock.Now().Add(time.Minute)) || tok.ExpiresIn != 60 {
			t.Fatalf("expires %v, in %d", g.ExpiresAt, tok.ExpiresIn)
		}
	})
	t.Run("negative leaves the request pending", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		handle := e.authorizeScope(t, e.register(t), "read")
		d := oauth.Decision[grantPayload]{UserID: "u", Approve: true, GrantTTL: -time.Hour}
		if _, err := e.srv.DecideWith(t.Context(), handle, d); !errors.Is(err, oauth.ErrInvalidOption) {
			t.Fatalf("err = %v", err)
		}
		if _, err := e.srv.Request(t.Context(), handle); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("New refuses NoExpiry without GrantStore", func(t *testing.T) {
		t.Parallel()
		_, err := oauth.New[grantPayload](plain{oauth.NewMemoryStore[grantPayload]()},
			oauth.WithIssuer(testIssuer), oauth.WithTTLs(oauth.TTLs{Grant: oauth.NoExpiry}))
		if !errors.Is(err, oauth.ErrInvalidOption) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("Decide refuses NoExpiry without GrantStore", func(t *testing.T) {
		t.Parallel()
		srv, err := oauth.New[grantPayload](plain{oauth.NewMemoryStore[grantPayload]()},
			oauth.WithIssuer(testIssuer), oauth.WithResource(testResource),
			oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}}), oauth.WithDCR(0))
		if err != nil {
			t.Fatal(err)
		}
		e := &env{srv: srv}
		handle := e.authorizeScope(t, e.register(t), "read")
		d := oauth.Decision[grantPayload]{UserID: "u", Approve: true, GrantTTL: oauth.NoExpiry}
		if _, err := srv.DecideWith(t.Context(), handle, d); !errors.Is(err, oauth.ErrInvalidOption) {
			t.Fatalf("err = %v", err)
		}
		if _, err := srv.Request(t.Context(), handle); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("other negative TTLs", func(t *testing.T) {
		t.Parallel()
		for _, o := range []oauth.Option{
			oauth.WithTTLs(oauth.TTLs{Grant: -2}), oauth.WithTTLs(oauth.TTLs{Access: oauth.NoExpiry}), oauth.WithLastUse(-1),
		} {
			if _, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer(testIssuer), o); !errors.Is(err, oauth.ErrInvalidOption) {
				t.Fatalf("err = %v", err)
			}
		}
	})
}

// grantReason returns the reason of the only grant of the user.
func grantReason(t *testing.T, e *env) string {
	t.Helper()
	gs, err := e.srv.FindGrants(t.Context(), oauth.GrantFilter{UserID: "user-1"})
	if err != nil || len(gs) != 1 || gs[0].RevokedAt.IsZero() {
		t.Fatalf("grants = %+v, %v", gs, err)
	}
	return gs[0].RevokeReason
}

func TestRevokeReasons(t *testing.T) {
	t.Parallel()
	tests := []struct {
		reason string
		revoke func(t *testing.T, e *env, clientID, code string, tok *oauth.TokenResponse)
	}{
		{oauth.RevokedByUser, func(t *testing.T, e *env, _, _ string, tok *oauth.TokenResponse) {
			t.Helper()
			if err := e.srv.RevokeGrant(t.Context(), "user-1", e.authenticate(t, tok.AccessToken).ID); err != nil {
				t.Fatal(err)
			}
		}},
		{oauth.RevokedByClient, func(t *testing.T, e *env, clientID, _ string, tok *oauth.TokenResponse) {
			t.Helper()
			if oerr := e.srv.Revoke(t.Context(), testIP, url.Values{"client_id": {clientID}, "token": {tok.RefreshToken}}, nil); oerr != nil {
				t.Fatal(oerr)
			}
		}},
		{oauth.RevokedCodeReuse, func(t *testing.T, e *env, clientID, code string, _ *oauth.TokenResponse) {
			t.Helper()
			if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(clientID, code, testRedirect, testVerifier), nil); oerr == nil {
				t.Fatal("code replay succeeded")
			}
		}},
		{oauth.RevokedTokenReuse, func(t *testing.T, e *env, clientID, _ string, tok *oauth.TokenResponse) {
			t.Helper()
			if _, oerr := e.refresh(t, clientID, tok.RefreshToken, ""); oerr != nil {
				t.Fatal(oerr)
			}
			if _, oerr := e.refresh(t, clientID, tok.RefreshToken, ""); oerr == nil {
				t.Fatal("token replay succeeded")
			}
		}},
		{"account_closed", func(t *testing.T, e *env, _, _ string, _ *oauth.TokenResponse) {
			t.Helper()
			n, err := e.srv.RevokeGrants(t.Context(), oauth.GrantSelector{UserID: "user-1"}, "account_closed")
			if err != nil || n != 1 {
				t.Fatalf("RevokeGrants = %d, %v", n, err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			clientID := e.register(t)
			code := e.approve(t, clientID, testRedirect).Get("code")
			tok, oerr := e.srv.Token(t.Context(), testIP, codeForm(clientID, code, testRedirect, testVerifier), nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			tt.revoke(t, e, clientID, code, tok)
			if got := grantReason(t, e); got != tt.reason {
				t.Fatalf("reason = %q, want %q", got, tt.reason)
			}
			// The first reason is kept.
			if n, err := e.srv.RevokeGrants(t.Context(), oauth.GrantSelector{UserID: "user-1"}, "later"); err != nil || n != 0 {
				t.Fatalf("RevokeGrants = %d, %v", n, err)
			}
			if got := grantReason(t, e); got != tt.reason {
				t.Fatalf("reason = %q, want %q", got, tt.reason)
			}
		})
	}
}

func TestRevokeGrants(t *testing.T) {
	t.Parallel()
	t.Run("one event per grant", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.tokens(t)
		e.tokens(t)
		n, err := e.srv.RevokeGrants(t.Context(), oauth.GrantSelector{UserID: "user-1"}, "account_closed")
		if err != nil || n != 2 {
			t.Fatalf("RevokeGrants = %d, %v", n, err)
		}
		e.events.mu.Lock()
		defer e.events.mu.Unlock()
		var revoked []oauth.Event
		for _, ev := range e.events.events {
			if ev.Type == oauth.EventRevoked {
				revoked = append(revoked, ev)
			}
		}
		if len(revoked) != 2 || revoked[0].Reason != "account_closed" || revoked[0].UserID != "user-1" ||
			revoked[0].ClientID == "" || revoked[0].GrantID == revoked[1].GrantID {
			t.Fatalf("events = %+v", revoked)
		}
	})
	t.Run("empty selector revokes nothing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, tok := e.tokens(t)
		if n, err := e.srv.RevokeGrants(t.Context(), oauth.GrantSelector{}, "x"); !errors.Is(err, oauth.ErrInvalidOption) || n != 0 {
			t.Fatalf("RevokeGrants = %d, %v", n, err)
		}
		e.authenticate(t, tok.AccessToken)
	})
	t.Run("without GrantStore", func(t *testing.T) {
		t.Parallel()
		srv, err := oauth.New[grantPayload](plain{oauth.NewMemoryStore[grantPayload]()}, oauth.WithIssuer(testIssuer))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.FindGrants(t.Context(), oauth.GrantFilter{}); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("FindGrants: %v", err)
		}
		if _, err := srv.RevokeGrants(t.Context(), oauth.GrantSelector{UserID: "u"}, "x"); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("RevokeGrants: %v", err)
		}
		q := oauth.NewTxQuerier(nil, nil)
		if _, err := srv.RevokeGrantsTx(t.Context(), q, oauth.GrantSelector{UserID: "u"}, "x"); !errors.Is(err, oauth.ErrTxUnsupported) {
			t.Errorf("RevokeGrantsTx: %v", err)
		}
	})
}

func TestRevokeGrantsTransaction(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	ctx := t.Context()
	_, tok := e.tokens(t)
	sel := oauth.GrantSelector{UserID: "user-1"}
	inCaller := func() error {
		return inTx(ctx, e, func(q oauth.TxQuerier) error {
			_, err := e.srv.RevokeGrantsTx(ctx, q, sel, "closed")
			return err
		})
	}
	for _, fail := range []string{"RevokeGrantTx", "audit"} {
		e.db.set(func() { e.db.fail = fail })
		if n, err := e.srv.RevokeGrants(ctx, sel, "closed"); !errors.Is(err, errStore) || n != 0 {
			t.Fatalf("%s: %d, %v", fail, n, err)
		}
		if err := inCaller(); !errors.Is(err, errStore) {
			t.Fatalf("%s: %v", fail, err)
		}
		if _, err := e.srv.Authenticate(ctx, tok.AccessToken); err != nil {
			t.Fatalf("%s: revoked despite the rollback: %v", fail, err)
		}
	}
	e.db.set(func() { e.db.fail = "" })
	if err := inCaller(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.Authenticate(ctx, tok.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("err = %v", err)
	}
	if err := inTx(ctx, e, func(q oauth.TxQuerier) error {
		_, err := e.srv.RevokeGrantsTx(ctx, q, oauth.GrantSelector{}, "x")
		return err
	}); !errors.Is(err, oauth.ErrInvalidOption) {
		t.Fatalf("empty selector: %v", err)
	}
}

func TestLastUseInTransaction(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	clientID, tok := e.tokens(t)
	e.db.set(func() { e.db.fail = "TouchGrantTx" })
	if _, oerr := e.srv.Token(t.Context(), testIP, refreshForm(clientID, tok.RefreshToken), nil); oerr == nil || oerr.Code != oauth.CodeServerError {
		t.Fatalf("err = %v, want server_error", oerr)
	}
}

func TestLastUse(t *testing.T) {
	t.Parallel()
	lastUsed := func(t *testing.T, e *env) time.Time {
		t.Helper()
		gs, err := e.srv.FindGrants(t.Context(), oauth.GrantFilter{})
		if err != nil || len(gs) != 1 {
			t.Fatalf("grants = %v, %v", gs, err)
		}
		return gs[0].LastUsedAt
	}
	t.Run("code exchange and refresh only", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		clientID, tok := e.tokens(t)
		start := e.clock.Now()
		if got := lastUsed(t, e); !got.Equal(start) {
			t.Fatalf("after the exchange: %v", got)
		}
		e.clock.Advance(time.Minute)
		e.authenticate(t, tok.AccessToken)
		if got := lastUsed(t, e); !got.Equal(start) {
			t.Fatalf("Authenticate recorded use: %v", got)
		}
		if _, oerr := e.refresh(t, clientID, tok.RefreshToken, ""); oerr != nil {
			t.Fatal(oerr)
		}
		if got := lastUsed(t, e); !got.Equal(start.Add(time.Minute)) {
			t.Fatalf("after the refresh: %v", got)
		}
	})
	t.Run("in Authenticate once per interval", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, oauth.WithLastUse(10*time.Minute))
		_, tok := e.tokens(t)
		start := e.clock.Now()
		e.clock.Advance(9 * time.Minute)
		e.authenticate(t, tok.AccessToken)
		if got := lastUsed(t, e); !got.Equal(start) {
			t.Fatalf("within the interval: %v", got)
		}
		e.clock.Advance(time.Minute)
		if g := e.authenticate(t, tok.AccessToken); !g.LastUsedAt.Equal(e.clock.Now()) {
			t.Fatalf("returned grant: %v", g.LastUsedAt)
		}
		if got := lastUsed(t, e); !got.Equal(start.Add(10 * time.Minute)) {
			t.Fatalf("after the interval: %v", got)
		}
	})
	t.Run("a failed write does not fail Authenticate", func(t *testing.T) {
		t.Parallel()
		st := &touchFails{MemoryStore: oauth.NewMemoryStore[grantPayload]()}
		clock := newClock()
		srv, err := oauth.New[grantPayload](st, oauth.WithIssuer(testIssuer), oauth.WithResource(testResource),
			oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}), oauth.WithDCR(0),
			oauth.WithClock(clock.Now), oauth.WithLastUse(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		e := &env{srv: srv}
		_, tok := e.tokens(t)
		clock.Advance(time.Hour - time.Second)
		for range 3 {
			e.authenticate(t, tok.AccessToken)
		}
		// One write for the exchange, one for the three requests.
		if st.calls != 2 {
			t.Fatalf("%d writes, want 2", st.calls)
		}
	})
	t.Run("needs GrantStore", func(t *testing.T) {
		t.Parallel()
		_, err := oauth.New[grantPayload](plain{oauth.NewMemoryStore[grantPayload]()},
			oauth.WithIssuer(testIssuer), oauth.WithLastUse(time.Minute))
		if !errors.Is(err, oauth.ErrInvalidOption) {
			t.Fatalf("err = %v", err)
		}
	})
}

type touchFails struct {
	*oauth.MemoryStore[grantPayload]

	calls int
}

func (s *touchFails) TouchGrant(context.Context, string, time.Time) error {
	s.calls++
	return errStore
}
