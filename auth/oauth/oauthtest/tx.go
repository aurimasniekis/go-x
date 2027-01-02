package oauthtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// FakeQuerier is an [oauth.Querier] that records the statements run through
// it and never touches a database. It lets [RunTx] check the transactional
// path without an SQL driver. Exec reports one affected row; queries return
// an error. The memory store ignores its querier, so a FakeQuerier is enough
// for it. It is safe for concurrent use.
type FakeQuerier struct {
	mu    sync.Mutex
	execs []string
}

// ExecContext records query and reports one affected row.
func (f *FakeQuerier) ExecContext(_ context.Context, query string, _ ...any) (sql.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, query)
	return driver.RowsAffected(1), nil
}

// QueryContext always returns an error: the fake holds no rows.
func (f *FakeQuerier) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, errNoRows
}

// QueryRowContext returns nil: the fake holds no rows, so callers must not
// Scan it.
func (f *FakeQuerier) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

// Execs returns the statements run through ExecContext, in order.
func (f *FakeQuerier) Execs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.execs)
}

var errNoRows = errors.New("oauthtest: FakeQuerier has no rows")

var _ oauth.Querier = (*FakeQuerier)(nil)

// RunTx checks the transactional path of the store returned by newStore, in
// subtests: every [oauth.TxStore] method (skipped when the store does not
// implement it), the server's DecideTx, TokenTx, RevokeTx,
// RevokeGrantTx and RotateClientSecretTx on top of them, and that a store without
// [oauth.TxStore] gets [oauth.ErrTxUnsupported]. [Run] does not call it.
//
// newQuerier returns the querier to pass; nil means a [FakeQuerier]. An SQL
// store passes its transaction here, rolled back or committed with t.Cleanup,
// and proves rollback in its own tests. It is called after the setup that
// uses the plain methods, and from then on the subtest reads and writes
// through the querier only, so that a database with one writer connection
// works. newStore and scope are as in Run.
func RunTx[S any](t *testing.T, newStore func(t *testing.T) oauth.Store[S], newQuerier func(t *testing.T) oauth.Querier, scope func(i int) S) {
	t.Helper()
	if newQuerier == nil {
		newQuerier = func(*testing.T) oauth.Querier { return &FakeQuerier{} }
	}
	s := txSuite[S]{suite: suite[S]{newStore, scope}, newQuerier: newQuerier}
	checks := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"ClientsTx", s.clientsTx},
		{"ManagedClientsTx", s.managedClientsTx},
		{"RequestsTx", s.requestsTx},
		{"CodesTx", s.codesTx},
		{"GrantsTx", s.grantsTx},
		{"GrantAdminTx", s.grantAdminTx},
		{"TokensTx", s.tokensTx},
		{"RepeatRoundTripTx", s.repeatRoundTripTx},
		{"RotateRefreshOnceTx", s.rotateRefreshOnceTx},
		{"ClaimRepeatTx", s.claimRepeatTx},
		{"ClaimRepeatLimitTx", s.claimRepeatLimitTx},
		{"AdoptReplacementTx", s.adoptReplacementTx},
		{"ServerTx", s.serverTx},
		{"EndpointsTx", s.endpointsTx},
		{"Unsupported", s.unsupported},
	}
	for _, c := range checks {
		t.Run(c.name, c.fn)
	}
}

type txSuite[S any] struct {
	suite[S]

	newQuerier func(t *testing.T) oauth.Querier
}

func (s txSuite[S]) txStore(t *testing.T) oauth.TxStore[S] {
	t.Helper()
	ts, ok := s.store(t).(oauth.TxStore[S])
	if !ok {
		t.Skip("store does not implement oauth.TxStore")
	}
	return ts
}

func must(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (s txSuite[S]) clientsTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	q := s.newQuerier(t)
	first, second := client(0, base), client(1, base.Add(time.Minute))
	first.AuthMethod, first.SecretDigest = "client_secret_basic", []byte("secret-1")
	must(t, "PutClientTx", st.PutClientTx(ctx, q, first))
	must(t, "PutClientTx", st.PutClientTx(ctx, q, second))
	got, err := st.ClientTx(ctx, q, first.ID)
	must(t, "ClientTx", err)
	equal(t, "ClientTx", got, first)
	_, err = st.ClientTx(ctx, q, "missing")
	notFound(t, "ClientTx", err)

	old := base.Add(time.Hour)
	must(t, "RotateClientSecretTx", st.RotateClientSecretTx(ctx, q, first.ID, []byte("secret-2"), old))
	must(t, "MarkClientUsedTx", st.MarkClientUsedTx(ctx, q, first.ID, old))
	got, err = st.ClientTx(ctx, q, first.ID)
	must(t, "ClientTx", err)
	first.SecretDigest, first.OldSecretDigest, first.OldSecretExpiresAt = []byte("secret-2"), []byte("secret-1"), old
	first.LastUsedAt = old
	equal(t, "rotated and used client", got, first)
	notFound(t, "RotateClientSecretTx", st.RotateClientSecretTx(ctx, q, "missing", []byte("x"), old))
	notFound(t, "MarkClientUsedTx", st.MarkClientUsedTx(ctx, q, "missing", old))

	n, err := st.CountUnusedClientsTx(ctx, q)
	must(t, "CountUnusedClientsTx", err)
	equal(t, "unused clients", n, 1)
	must(t, "EvictOldestUnusedTx", st.EvictOldestUnusedTx(ctx, q, 5))
	_, err = st.ClientTx(ctx, q, second.ID)
	notFound(t, "evicted client", err)
	_, err = st.ClientTx(ctx, q, first.ID)
	must(t, "ClientTx of a used client", err)
}

func (s txSuite[S]) managedClientsTx(t *testing.T) {
	t.Helper()
	st, ok := s.txStore(t).(interface {
		oauth.TxStore[S]
		oauth.ManagedClientStore
	})
	if !ok {
		t.Skip("store does not implement oauth.ManagedClientStore")
	}
	ctx, q := t.Context(), s.newQuerier(t)
	c := fullClient[S](st, 0)
	must(t, "InsertClientTx", st.InsertClientTx(ctx, q, c))
	if err := st.InsertClientTx(ctx, q, c); !errors.Is(err, oauth.ErrClientExists) {
		t.Fatalf("InsertClientTx twice: err = %v, want ErrClientExists", err)
	}
	got, err := st.ClientTx(ctx, q, c.ID)
	must(t, "ClientTx", err)
	sameClient(t, "inserted client", got, c)
	in, want := edit(c)
	must(t, "UpdateClientTx", st.UpdateClientTx(ctx, q, in))
	got, err = st.ClientTx(ctx, q, c.ID)
	must(t, "ClientTx", err)
	sameClient(t, "updated client (only the editable fields)", got, want)

	// Managed clients, used or not, are not counted or evicted.
	unused, dynamic := managedClient(1, base), client(2, base.Add(time.Minute))
	must(t, "InsertClientTx", st.InsertClientTx(ctx, q, unused))
	must(t, "PutClientTx", st.PutClientTx(ctx, q, dynamic))
	n, err := st.CountUnusedClientsTx(ctx, q)
	must(t, "CountUnusedClientsTx", err)
	equal(t, "unused clients, managed ones left out", n, 1)
	must(t, "EvictOldestUnusedTx", st.EvictOldestUnusedTx(ctx, q, 10))
	_, err = st.ClientTx(ctx, q, dynamic.ID)
	notFound(t, "evicted self-registered client", err)
	for _, id := range []string{c.ID, unused.ID} {
		_, err = st.ClientTx(ctx, q, id)
		must(t, "ClientTx of a managed client after eviction", err)
	}

	must(t, "DeleteClientTx", st.DeleteClientTx(ctx, q, c.ID))
	_, err = st.ClientTx(ctx, q, c.ID)
	notFound(t, "ClientTx after delete", err)
	notFound(t, "DeleteClientTx twice", st.DeleteClientTx(ctx, q, c.ID))
	notFound(t, "UpdateClientTx of a deleted client", st.UpdateClientTx(ctx, q, c))
}

func (s txSuite[S]) requestsTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	want := oauth.PendingRequest{
		ClientID: "c", ClientName: "n", RedirectURI: "https://client.example/cb", Scopes: []string{"read"},
		Resource: "https://r.example", CreatedAt: base, ExpiresAt: base.Add(time.Minute),
	}
	digest := []byte("request")
	must(t, "PutRequest", st.PutRequest(ctx, digest, want))
	q := s.newQuerier(t)
	got, err := st.RequestTx(ctx, q, digest)
	must(t, "RequestTx", err)
	equal(t, "RequestTx", got, want)
	got, err = st.TakeRequestTx(ctx, q, digest)
	must(t, "TakeRequestTx", err)
	equal(t, "TakeRequestTx", got, want)
	_, err = st.TakeRequestTx(ctx, q, digest)
	notFound(t, "TakeRequestTx twice", err)
	_, err = st.RequestTx(ctx, q, digest)
	notFound(t, "RequestTx after take", err)
}

func (s txSuite[S]) codesTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	q := s.newQuerier(t)
	// Stores with foreign keys need the grant first.
	g := oauth.Grant[S]{ID: "g", ClientID: "c", UserID: "u", Scope: s.scope(1), CreatedAt: base, ExpiresAt: base.Add(time.Hour)}
	must(t, "PutGrantTx", st.PutGrantTx(ctx, q, g))
	want := oauth.CodeRecord{
		GrantID: g.ID, ClientID: "c", RedirectURI: "https://client.example/cb", CodeChallenge: "ch",
		CreatedAt: base, ExpiresAt: base.Add(time.Minute),
	}
	digest := []byte("code")
	must(t, "PutCodeTx", st.PutCodeTx(ctx, q, digest, want))
	got, err := st.CodeTx(ctx, q, digest)
	must(t, "CodeTx", err)
	equal(t, "CodeTx", got, want)
	at := base.Add(time.Second)
	got, err = st.TakeCodeTx(ctx, q, digest, at)
	must(t, "TakeCodeTx", err)
	equal(t, "first TakeCodeTx", got, want)
	got, err = st.TakeCodeTx(ctx, q, digest, at.Add(time.Second))
	must(t, "TakeCodeTx", err)
	want.UsedAt = at
	equal(t, "second TakeCodeTx", got, want)
	got, err = st.CodeTx(ctx, q, digest)
	must(t, "CodeTx after take", err)
	equal(t, "CodeTx after take", got, want)
	_, err = st.TakeCodeTx(ctx, q, []byte("missing"), at)
	notFound(t, "TakeCodeTx", err)
}

func (s txSuite[S]) grantsTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	q := s.newQuerier(t)
	want := oauth.Grant[S]{
		ID: "g", ClientID: "c", ClientName: "n", UserID: "u", Resource: "https://r.example", Scopes: []string{"read"},
		NoRefresh: true, Scope: s.scope(1), CreatedAt: base, ExpiresAt: base.Add(time.Hour),
	}
	must(t, "PutGrantTx", st.PutGrantTx(ctx, q, want))
	got, err := st.GrantTx(ctx, q, want.ID)
	must(t, "GrantTx", err)
	equal(t, "GrantTx", got, want)
	at := base.Add(time.Minute)
	must(t, "RevokeGrantTx", st.RevokeGrantTx(ctx, q, want.ID, at))
	must(t, "RevokeGrantTx again", st.RevokeGrantTx(ctx, q, want.ID, at.Add(time.Minute)))
	got, err = st.GrantTx(ctx, q, want.ID)
	must(t, "GrantTx", err)
	want.RevokedAt = at
	equal(t, "revoked grant", got, want)
	_, err = st.GrantTx(ctx, q, "missing")
	notFound(t, "GrantTx", err)
	notFound(t, "RevokeGrantTx", st.RevokeGrantTx(ctx, q, "missing", at))
}

func (s txSuite[S]) tokensTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	q := s.newQuerier(t)
	g := oauth.Grant[S]{ID: "g", ClientID: "c", UserID: "u", Scope: s.scope(1), CreatedAt: base, ExpiresAt: base.Add(time.Hour)}
	must(t, "PutGrantTx", st.PutGrantTx(ctx, q, g))
	want := oauth.TokenRecord{ID: "t", Kind: oauth.KindRefresh, GrantID: g.ID, CreatedAt: base, ExpiresAt: base.Add(time.Minute)}
	digest := []byte("token")
	must(t, "PutTokenTx", st.PutTokenTx(ctx, q, digest, want))
	got, err := st.TokenByDigestTx(ctx, q, digest)
	must(t, "TokenByDigestTx", err)
	equal(t, "TokenByDigestTx", got, want)
	_, err = st.TokenByDigestTx(ctx, q, []byte("missing"))
	notFound(t, "TokenByDigestTx", err)
	at := base.Add(time.Second)
	first, err := st.MarkRefreshUsedTx(ctx, q, want.ID, at)
	must(t, "MarkRefreshUsedTx", err)
	equal(t, "first use", first, true)
	first, err = st.MarkRefreshUsedTx(ctx, q, want.ID, at.Add(time.Second))
	must(t, "MarkRefreshUsedTx", err)
	equal(t, "second use", first, false)
	got, err = st.TokenByDigestTx(ctx, q, digest)
	must(t, "TokenByDigestTx", err)
	want.UsedAt = at
	equal(t, "used token", got, want)
	_, err = st.MarkRefreshUsedTx(ctx, q, "missing", at)
	notFound(t, "MarkRefreshUsedTx", err)
}

const (
	txClient   = "oauthtest-tx"
	txRedirect = "https://client.example/cb"
)

func server[S any](t *testing.T, st oauth.Store[S]) *oauth.Server[S] {
	t.Helper()
	srv, err := oauth.New(st,
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithStaticClients(oauth.StaticClient{ID: txClient, RedirectURIs: []string{txRedirect}}),
		oauth.WithClock(func() time.Time { return base }))
	must(t, "New", err)
	return srv
}

func authorize[S any](t *testing.T, srv *oauth.Server[S]) string {
	t.Helper()
	handle, oerr := srv.Authorize(t.Context(), "192.0.2.1", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: txClient, RedirectURI: txRedirect,
		CodeChallenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		t.Fatalf("Authorize: %v", oerr)
	}
	return handle
}

func (s txSuite[S]) serverTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	srv := server[S](t, st)
	handle := authorize(t, srv)
	querier := s.newQuerier(t)
	q := oauth.NewTxQuerier(querier, nil)
	d := oauth.Decision[S]{UserID: "u", Approve: true, Payload: s.scope(1)}
	res, err := srv.DecideTx(ctx, q, handle, d)
	must(t, "DecideTx", err)
	g, err := st.GrantTx(ctx, querier, res.GrantID)
	must(t, "GrantTx of the decided grant", err)
	equal(t, "grant payload", g.Scope, d.Payload)
	_, err = srv.DecideTx(ctx, q, handle, d)
	if !errors.Is(err, oauth.ErrUnknownRequest) {
		t.Fatalf("second DecideTx: err = %v, want ErrUnknownRequest", err)
	}
	must(t, "RevokeGrantTx", srv.RevokeGrantTx(ctx, q, "u", res.GrantID))
	g, err = st.GrantTx(ctx, querier, res.GrantID)
	must(t, "GrantTx", err)
	equal(t, "revoked at", g.RevokedAt, base)

	c := client(0, base)
	c.ID, c.AuthMethod, c.SecretDigest = "oauth_cc_"+"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "client_secret_post", []byte("old")
	must(t, "PutClientTx", st.PutClientTx(ctx, querier, c))
	secret, err := srv.RotateClientSecretTx(ctx, q, c.ID, 0)
	must(t, "RotateClientSecretTx", err)
	got, err := st.ClientTx(ctx, querier, c.ID)
	must(t, "ClientTx", err)
	if secret == "" || string(got.SecretDigest) == "old" {
		t.Fatal("RotateClientSecretTx did not replace the secret")
	}
}

// endpointsTx checks TokenTx and RevokeTx. The requests are prepared before
// the querier is asked for, since PrepareToken and PrepareRevoke read through
// the plain methods.
func (s txSuite[S]) endpointsTx(t *testing.T) {
	t.Helper()
	st, ctx := s.txStore(t), t.Context()
	srv := server[S](t, st)
	const ip, verifier = "192.0.2.1", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	code := func() url.Values {
		t.Helper()
		handle := authorize(t, srv) //nolint:contextcheck // it uses t.Context(), which ctx is
		loc, err := srv.Decide(ctx, handle, "u", true, s.scope(1))
		must(t, "Decide", err)
		u, err := url.Parse(loc)
		must(t, "parse redirect", err)
		return url.Values{
			"grant_type": {"authorization_code"}, "client_id": {txClient}, "redirect_uri": {txRedirect},
			"code": {u.Query().Get("code")}, "code_verifier": {verifier},
		}
	}
	tokens := func() *oauth.TokenResponse {
		t.Helper()
		resp, oerr := srv.Token(ctx, ip, code(), nil)
		if oerr != nil {
			t.Fatalf("Token: %v", oerr)
		}
		return resp
	}
	prepare := func(form url.Values) *oauth.TokenRequest {
		t.Helper()
		r, oerr := srv.PrepareToken(ctx, ip, form, nil)
		if oerr != nil {
			t.Fatalf("PrepareToken: %v", oerr)
		}
		return r
	}
	exchange := prepare(code())
	refresh := prepare(url.Values{"grant_type": {"refresh_token"}, "client_id": {txClient}, "refresh_token": {tokens().RefreshToken}})
	revoke, oerr := srv.PrepareRevoke(ctx, ip, url.Values{"client_id": {txClient}, "token": {tokens().AccessToken}}, nil)
	if oerr != nil {
		t.Fatalf("PrepareRevoke: %v", oerr)
	}

	querier := s.newQuerier(t)
	q := oauth.NewTxQuerier(querier, nil)
	for _, c := range []struct {
		name string
		req  *oauth.TokenRequest
	}{{"code", exchange}, {"refresh token", refresh}} {
		res, err := srv.TokenTx(ctx, q, c.req)
		must(t, "TokenTx "+c.name, err)
		if res.Response == nil || res.Refused != nil {
			t.Fatalf("TokenTx %s = %+v", c.name, res)
		}
		grantID := res.GrantID
		// The same request again is a replay: refused, and the grant is
		// revoked in the same transaction.
		res, err = srv.TokenTx(ctx, q, c.req)
		must(t, "TokenTx replayed "+c.name, err)
		if res.Response != nil || res.Refused == nil || res.Refused.Code != oauth.CodeInvalidGrant {
			t.Fatalf("TokenTx replayed %s = %+v", c.name, res)
		}
		g, err := st.GrantTx(ctx, querier, grantID)
		must(t, "GrantTx", err)
		equal(t, "revoked at after a replayed "+c.name, g.RevokedAt, base)
	}
	res, err := srv.RevokeTx(ctx, q, revoke)
	must(t, "RevokeTx", err)
	equal(t, "revoked", res.Revoked, true)
	g, err := st.GrantTx(ctx, querier, res.GrantID)
	must(t, "GrantTx", err)
	equal(t, "revoked at", g.RevokedAt, base)
}

// plainStore hides the TxStore methods of a store.
type plainStore[S any] struct{ oauth.Store[S] }

func (s txSuite[S]) unsupported(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	srv := server[S](t, plainStore[S]{s.store(t)})
	handle := authorize(t, srv)
	q := oauth.NewTxQuerier(s.newQuerier(t), nil)
	_, err := srv.DecideTx(ctx, q, handle, oauth.Decision[S]{UserID: "u", Approve: true, Payload: s.scope(1)})
	if !errors.Is(err, oauth.ErrTxUnsupported) {
		t.Errorf("DecideTx: err = %v, want ErrTxUnsupported", err)
	}
	if err := srv.RevokeGrantTx(ctx, q, "u", "g"); !errors.Is(err, oauth.ErrTxUnsupported) {
		t.Errorf("RevokeGrantTx: err = %v, want ErrTxUnsupported", err)
	}
	_, err = srv.TokenTx(ctx, q, &oauth.TokenRequest{})
	if !errors.Is(err, oauth.ErrTxUnsupported) {
		t.Errorf("TokenTx: err = %v, want ErrTxUnsupported", err)
	}
}
