package sqlstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/oauth/oauthtest"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

const (
	oauthRedirect = "https://client.example/cb"
	oauthVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	oauthIP       = "192.0.2.1"
)

var oauthEpoch = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

// openQuiet returns an empty database whose slow-transaction guard skips the
// transactions that are large or create files' first tables: how long they take
// depends on the machine's disk.
func openQuiet(t *testing.T) *sqlitedb.DB {
	t.Helper()
	return sqlitetest.Open(t, sqlitetest.Exempt("sqlstore.install", "sqlstore.install_oauth", "oauth.purge",
		"oauth.put_grant")) // the conformance suite stores over a thousand
}

// openOAuthDB returns a new database with the OAuth tables installed.
func openOAuthDB(t *testing.T, opts ...sqlstore.Option) *sqlitedb.DB {
	t.Helper()
	db := openQuiet(t)
	if err := sqlstore.InstallOAuth(t.Context(), db, opts...); err != nil {
		t.Fatalf("InstallOAuth: %v", err)
	}
	return db
}

func oauthScope(i int) scope { return scope{Org: fmt.Sprint("org-", i), Roles: []string{"reader"}} }

func TestOAuthStore(t *testing.T) {
	t.Parallel()
	custom := sqlstore.WithTables(sqlstore.Tables{
		OAuthClients: "app_clients", OAuthRequests: "app_requests", OAuthCodes: "app_codes",
		OAuthGrants: "app_grants", OAuthTokens: "app_tokens",
	})
	for name, opts := range map[string][]sqlstore.Option{"DefaultTables": nil, "CustomTables": {custom}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			oauthtest.Run(t, func(t *testing.T) oauth.Store[scope] {
				t.Helper()
				return sqlstore.OAuth[scope](openOAuthDB(t, opts...), opts...)
			}, oauthScope)
		})
	}
}

func TestInstallOAuth(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openQuiet(t)
	if err := sqlstore.Install(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Install alone leaves the authorization server tables out.
	if err := sqlstore.VerifyOAuth(ctx, db); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Errorf("VerifyOAuth after Install = %v, want ErrTableMissing", err)
	}
	for range 2 {
		if err := sqlstore.InstallOAuth(ctx, db); err != nil {
			t.Fatalf("InstallOAuth: %v", err)
		}
	}
	if err := sqlstore.VerifyOAuth(ctx, db); err != nil {
		t.Errorf("VerifyOAuth: %v", err)
	}
	if err := sqlstore.InstallOAuth(ctx, nil); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("InstallOAuth(nil) = %v", err)
	}
	if err := sqlstore.VerifyOAuth(ctx, nil); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("VerifyOAuth(nil) = %v", err)
	}
	bad := sqlstore.WithTables(sqlstore.Tables{OAuthTokens: "auth_oauth_codes"}) //nolint:gosec // table names, not credentials
	if err := sqlstore.InstallOAuth(ctx, db, bad); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("InstallOAuth with duplicate names = %v", err)
	}
	if err := sqlstore.VerifyOAuth(ctx, db, bad); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("VerifyOAuth with duplicate names = %v", err)
	}
	if _, err := sqlstore.OAuthSchemaFor(bad); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("OAuthSchemaFor with duplicate names = %v", err)
	}
}

func TestOAuthSchema(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openQuiet(t)
	if _, err := db.Write().ExecContext(ctx, sqlstore.OAuthSchema); err != nil {
		t.Fatal(err)
	}
	if err := sqlstore.VerifyOAuth(ctx, db); err != nil {
		t.Fatal(err)
	}
	if def, err := sqlstore.OAuthSchemaFor(); err != nil || def != sqlstore.OAuthSchema {
		t.Errorf("OAuthSchemaFor() differs from OAuthSchema: %v", err)
	}
	got, err := sqlstore.OAuthSchemaFor(sqlstore.WithTables(sqlstore.Tables{
		OAuthClients: "a1", OAuthRequests: "a2", OAuthCodes: "a3", OAuthGrants: "a4", OAuthTokens: "a5",
	}))
	if err != nil || strings.Contains(got, "auth_oauth") || !strings.Contains(got, "a4_user ON a4") {
		t.Errorf("OAuthSchemaFor = %v\n%s", err, got)
	}
}

func TestInstallOAuthRejectsOtherColumns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openQuiet(t)
	if _, err := db.Write().ExecContext(ctx, `CREATE TABLE auth_oauth_tokens (token TEXT NOT NULL PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	err := sqlstore.InstallOAuth(ctx, db)
	if !errors.Is(err, sqlitedb.ErrSchemaMismatch) || !strings.Contains(err.Error(), "auth_oauth_tokens") {
		t.Fatalf("InstallOAuth = %v, want ErrSchemaMismatch naming the table", err)
	}
	var n int
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'auth_oauth_clients'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("auth_oauth_clients exists after a failed InstallOAuth: %d, %v", n, err)
	}
}

// oauthServer is a server with dynamic confidential clients on st.
func oauthServer(t *testing.T, st oauth.Store[scope], opts ...oauth.Option) *oauth.Server[scope] {
	t.Helper()
	srv, err := oauth.New[scope](st, append([]oauth.Option{
		oauth.WithIssuer("https://auth.example.com"), oauth.WithDCR(0),
		oauth.WithConfidentialClients(), oauth.WithClock(func() time.Time { return oauthEpoch }),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// authorization is a registered client with an approved, unexchanged code.
type authorization struct {
	reg          oauth.Registration
	handle, code string
}

func (a authorization) exchange() url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "code": {a.code},
		"redirect_uri": {oauthRedirect}, "code_verifier": {oauthVerifier},
	}
}

func (a authorization) clientAuth() *oauth.ClientAuth {
	return &oauth.ClientAuth{ID: a.reg.ClientID, Secret: a.reg.ClientSecret}
}

// authorize registers a client that authenticates with method ("" for a
// public one) and approves a request of it.
func authorize(t *testing.T, srv *oauth.Server[scope], method string) authorization {
	t.Helper()
	ctx := t.Context()
	reg, oerr := srv.Register(ctx, oauthIP, oauth.Registration{
		RedirectURIs: []string{oauthRedirect}, TokenEndpointAuthMethod: method,
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	sum := sha256.Sum256([]byte(oauthVerifier))
	handle, oerr := srv.Authorize(ctx, oauthIP, oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: oauthRedirect,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	loc, err := srv.Decide(ctx, handle, "alice", true, oauthScope(1))
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	return authorization{reg: *reg, handle: handle, code: u.Query().Get("code")}
}

// dump returns every value of every table of db as one string.
func dump(t *testing.T, db *sqlitedb.DB, tables ...string) string {
	t.Helper()
	var sb strings.Builder
	for _, table := range tables {
		rows, err := db.Read().QueryContext(t.Context(), `SELECT * FROM `+table)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				if b, ok := v.([]byte); ok {
					v = string(b)
				}
				fmt.Fprintln(&sb, v)
			}
			n++
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Errorf("%s is empty: the check does not cover it", table)
		}
	}
	return sb.String()
}

// A whole flow leaves no handle, code, token or client secret in any table.
func TestOAuthStoresNoSecrets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openOAuthDB(t)
	srv := oauthServer(t, sqlstore.OAuth[scope](db))
	a := authorize(t, srv, "client_secret_basic")
	first, oerr := srv.Token(ctx, oauthIP, a.exchange(), a.clientAuth())
	if oerr != nil {
		t.Fatal(oerr)
	}
	second, oerr := srv.Token(ctx, oauthIP, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {first.RefreshToken},
	}, a.clientAuth())
	if oerr != nil {
		t.Fatal(oerr)
	}
	rotated, err := srv.RotateClientSecret(ctx, a.reg.ClientID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// One request is left pending so that its table has a row.
	pending := authorize(t, srv, "client_secret_basic")
	sum := sha256.Sum256([]byte(oauthVerifier))
	handle, oerr := srv.Authorize(ctx, oauthIP, oauth.AuthorizeParams{
		ResponseType: "code", ClientID: pending.reg.ClientID, RedirectURI: oauthRedirect,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		t.Fatal(oerr)
	}

	all := dump(t, db, "auth_oauth_clients", "auth_oauth_requests", "auth_oauth_codes", "auth_oauth_grants", "auth_oauth_tokens")
	for name, secret := range map[string]string{
		"code": a.code, "pending code": pending.code, "handle": a.handle, "pending handle": handle,
		"access token": first.AccessToken, "refresh token": first.RefreshToken,
		"rotated access token": second.AccessToken, "rotated refresh token": second.RefreshToken,
		"client secret": a.reg.ClientSecret, "rotated client secret": rotated,
	} {
		if secret == "" {
			t.Fatalf("no %s", name)
		}
		if strings.Contains(all, secret) {
			t.Errorf("the %s is stored in plain text", name)
		}
	}
}

// Code exchange and refresh rotation are single use when the calls race, the
// same on the SQL store as on the MemoryStore.
func TestOAuthSingleUseUnderConcurrency(t *testing.T) {
	t.Parallel()
	for name, newStore := range map[string]func(t *testing.T) oauth.Store[scope]{
		"MemoryStore": func(*testing.T) oauth.Store[scope] { return oauth.NewMemoryStore[scope]() },
		"OAuthStore": func(t *testing.T) oauth.Store[scope] {
			t.Helper()
			return sqlstore.OAuth[scope](openOAuthDB(t))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			srv := oauthServer(t, newStore(t))
			// Public clients: concurrent secret checks of one client are
			// throttled, which would refuse calls before they reach the store.
			race := func(a authorization, form url.Values) (won []oauth.TokenResponse) {
				form.Set("client_id", a.reg.ClientID)
				var (
					mu sync.Mutex
					wg sync.WaitGroup
				)
				for range 8 {
					wg.Go(func() {
						res, oerr := srv.Token(ctx, oauthIP, form, nil)
						if oerr != nil {
							if oerr.Code != oauth.CodeInvalidGrant {
								t.Errorf("Token: %v", oerr)
							}
							return
						}
						mu.Lock()
						defer mu.Unlock()
						won = append(won, *res)
					})
				}
				wg.Wait()
				return won
			}

			// The losers are replays, which revoke the grant: that can happen
			// before the winner has read it, so none may succeed at all.
			a := authorize(t, srv, "")
			exchanged := race(a, a.exchange())
			if len(exchanged) > 1 {
				t.Fatalf("%d concurrent code exchanges succeeded, want at most 1", len(exchanged))
			}
			for _, res := range exchanged {
				if _, err := srv.Authenticate(ctx, res.AccessToken); err == nil {
					t.Error("the access token still verifies after a code replay")
				}
			}
			b := authorize(t, srv, "")
			form := b.exchange()
			form.Set("client_id", b.reg.ClientID)
			first, oerr := srv.Token(ctx, oauthIP, form, nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first.RefreshToken}}
			won := race(b, refresh)
			if len(won) != 1 {
				t.Fatalf("%d concurrent refreshes succeeded, want 1", len(won))
			}
			// Reuse revoked the grant, the winner's new tokens included.
			if _, err := srv.Authenticate(ctx, won[0].AccessToken); err == nil {
				t.Error("the access token still verifies after refresh token reuse")
			}
		})
	}
}

// Stores on separate handles of one database file behave like separate
// processes: each operation still has exactly one winner.
func TestOAuthAtomicAcrossDatabases(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "oauth.db")
	var stores []*sqlstore.OAuthStore[scope]
	for range 4 {
		db, err := sqlitedb.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := sqlstore.InstallOAuth(ctx, db); err != nil {
			t.Fatal(err)
		}
		stores = append(stores, sqlstore.OAuth[scope](db))
	}
	for i := range 10 {
		digest, id := []byte{byte(i)}, fmt.Sprint("tok-", i)
		later := oauthEpoch.Add(time.Hour)
		if err := errors.Join(
			stores[0].PutRequest(ctx, digest, oauth.PendingRequest{ExpiresAt: later}),
			stores[0].PutCode(ctx, digest, oauth.CodeRecord{ExpiresAt: later}),
			stores[0].PutToken(ctx, digest, oauth.TokenRecord{ID: id, ExpiresAt: later}),
		); err != nil {
			t.Fatal(err)
		}
		var requests, codes, tokens atomic.Int32
		var wg sync.WaitGroup
		for _, st := range stores {
			wg.Go(func() {
				if _, err := st.TakeRequest(ctx, digest); err == nil {
					requests.Add(1)
				} else if !errors.Is(err, oauth.ErrNotFound) {
					t.Errorf("TakeRequest: %v", err)
				}
				if c, err := st.TakeCode(ctx, digest, oauthEpoch); err != nil {
					t.Errorf("TakeCode: %v", err)
				} else if c.UsedAt.IsZero() {
					codes.Add(1)
				}
				if first, err := st.MarkRefreshUsed(ctx, id, oauthEpoch); err != nil {
					t.Errorf("MarkRefreshUsed: %v", err)
				} else if first {
					tokens.Add(1)
				}
			})
		}
		wg.Wait()
		if requests.Load() != 1 || codes.Load() != 1 || tokens.Load() != 1 {
			t.Fatalf("round %d: winners: requests %d, codes %d, tokens %d; want 1 each",
				i, requests.Load(), codes.Load(), tokens.Load())
		}
	}
}

func count(t *testing.T, db *sqlitedb.DB, table string) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Purge deletes what expired or was revoked before the cutoff, in more than
// one batch when needed, and keeps the rest and every client.
func TestOAuthPurge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openOAuthDB(t)
	st := sqlstore.OAuth[scope](db)
	cutoff := oauthEpoch
	old, fresh := cutoff.Add(-time.Millisecond), cutoff
	const backlog = 1500
	if _, err := db.Write().ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO auth_oauth_tokens SELECT CAST(i AS BLOB), 'bulk-' || i, 'access', 'g', 0, 1, 0, '', '', 0, 0, 0, '' FROM n`, backlog); err != nil {
		t.Fatal(err)
	}
	for i, at := range []time.Time{old, fresh} {
		d := []byte{'d', byte(i)}
		if err := errors.Join(
			st.PutClient(ctx, oauth.Client{ID: fmt.Sprint("c", i), CreatedAt: at}),
			st.PutRequest(ctx, d, oauth.PendingRequest{ExpiresAt: at}),
			st.PutCode(ctx, d, oauth.CodeRecord{ExpiresAt: at}),
			st.PutToken(ctx, d, oauth.TokenRecord{ID: fmt.Sprint("t", i), ExpiresAt: at}),
			st.PutGrant(ctx, oauth.Grant[scope]{ID: fmt.Sprint("expired", i), ExpiresAt: at}),
			st.PutGrant(ctx, oauth.Grant[scope]{ID: fmt.Sprint("revoked", i), ExpiresAt: cutoff.Add(time.Hour), RevokedAt: at}),
		); err != nil {
			t.Fatal(err)
		}
	}
	// A grant without an end date has not expired.
	if err := st.PutGrant(ctx, oauth.Grant[scope]{ID: "endless"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Purge(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]int{
		"auth_oauth_clients": 2, "auth_oauth_requests": 1, "auth_oauth_codes": 1,
		"auth_oauth_tokens": 1, "auth_oauth_grants": 3,
	} {
		if got := count(t, db, table); got != want {
			t.Errorf("%s has %d rows after Purge, want %d", table, got, want)
		}
	}

	// PurgeRequests touches pending requests only.
	if err := st.PurgeRequests(ctx, cutoff.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if r, c := count(t, db, "auth_oauth_requests"), count(t, db, "auth_oauth_codes"); r != 0 || c != 1 {
		t.Errorf("after PurgeRequests: %d requests, %d codes; want 0, 1", r, c)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := st.Purge(canceled, cutoff); err == nil {
		t.Error("Purge with a canceled context succeeded")
	}
}

func TestOAuthMaxRequests(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := sqlstore.OAuth[scope](openOAuthDB(t))
	st.MaxRequests = 2
	put := func(digest string, created time.Time) error {
		return st.PutRequest(ctx, []byte(digest), oauth.PendingRequest{CreatedAt: created, ExpiresAt: created.Add(time.Minute)})
	}
	if err := errors.Join(put("a", oauthEpoch), put("b", oauthEpoch.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err := put("c", oauthEpoch.Add(time.Minute)); !errors.Is(err, oauth.ErrStoreFull) {
		t.Fatalf("over the bound = %v, want ErrStoreFull", err)
	}
	if err := put("b", oauthEpoch.Add(time.Minute)); err != nil {
		t.Errorf("replacing a request of a full store: %v", err)
	}
	// "a" has expired by now and makes room.
	if err := put("c", oauthEpoch.Add(2*time.Minute)); err != nil {
		t.Fatalf("after a request expired: %v", err)
	}
	if _, err := st.Request(ctx, []byte("a")); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("expired request = %v, want ErrNotFound", err)
	}
}

func TestOAuthEvictNegative(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openOAuthDB(t)
	st := sqlstore.OAuth[scope](db)
	if err := st.PutClient(ctx, oauth.Client{ID: "c"}); err != nil {
		t.Fatal(err)
	}
	if err := st.EvictOldestUnused(ctx, -1); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "auth_oauth_clients"); n != 1 {
		t.Errorf("EvictOldestUnused(-1) left %d clients, want 1", n)
	}
}

// A payload that JSON cannot encode, and rows damaged outside the store, are
// errors and not missing records.
func TestOAuthBadData(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openOAuthDB(t)
	bad := sqlstore.OAuth[func()](db)
	if err := bad.PutGrant(ctx, oauth.Grant[func()]{ID: "g", Scope: func() {}}); err == nil {
		t.Error("PutGrant stored a func payload")
	}
	st := sqlstore.OAuth[scope](db)
	d := []byte("d")
	if err := errors.Join(
		st.PutClient(ctx, oauth.Client{ID: "c"}),
		st.PutRequest(ctx, d, oauth.PendingRequest{}),
		st.PutGrant(ctx, oauth.Grant[scope]{ID: "g", UserID: "u"}),
		st.PutGrant(ctx, oauth.Grant[scope]{ID: "h", UserID: "v"}),
	); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE auth_oauth_clients SET redirect_uris = '{'`, `UPDATE auth_oauth_requests SET scopes = '{'`,
		`UPDATE auth_oauth_grants SET payload = '{' WHERE id = 'g'`, `UPDATE auth_oauth_grants SET scopes = '{' WHERE id = 'h'`,
	} {
		if _, err := db.Write().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, clientErr := st.Client(ctx, "c")
	_, requestErr := st.Request(ctx, d)
	_, takeErr := st.TakeRequest(ctx, d)
	_, grantErr := st.Grant(ctx, "g")
	_, scopesErr := st.Grant(ctx, "h")
	_, listErr := st.ListGrants(ctx, "u")
	for name, err := range map[string]error{
		"Client": clientErr, "Request": requestErr, "TakeRequest": takeErr, "Grant": grantErr,
		"Grant scopes": scopesErr, "ListGrants": listErr,
	} {
		if err == nil || errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("%s = %v, want a decode error", name, err)
		}
	}
}

// openTxDB returns a database with the OAuth tables, whose slow-transaction
// guard also skips the server's transactions.
func openTxDB(t *testing.T, opts ...sqlstore.Option) *sqlitedb.DB {
	t.Helper()
	db := sqlitetest.Open(t, sqlitetest.Exempt("sqlstore.install", "sqlstore.install_oauth", "test", "oauth.register",
		"oauth.put_request", "oauth.decide", "oauth.token", "oauth.revoke", "backoff.update"))
	if err := sqlstore.InstallOAuth(t.Context(), db, opts...); err != nil {
		t.Fatalf("InstallOAuth: %v", err)
	}
	return db
}

func TestOAuthStoreTx(t *testing.T) {
	t.Parallel()
	custom := sqlstore.WithTables(sqlstore.Tables{
		OAuthClients: "app_clients", OAuthRequests: "app_requests", OAuthCodes: "app_codes",
		OAuthGrants: "app_grants", OAuthTokens: "app_tokens",
	})
	for name, opts := range map[string][]sqlstore.Option{"DefaultTables": nil, "CustomTables": {custom}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var dbs sync.Map // *testing.T to the database of its store
			oauthtest.RunTx(t, func(t *testing.T) oauth.Store[scope] {
				t.Helper()
				db := openTxDB(t, opts...)
				dbs.Store(t, db)
				return sqlstore.OAuth[scope](db, opts...)
			}, func(t *testing.T) oauth.Querier {
				t.Helper()
				v, _ := dbs.Load(t)
				db, ok := v.(*sqlitedb.DB)
				if !ok {
					t.Fatal("no database")
				}
				tx, err := db.Write().BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback() })
				return tx
			}, oauthScope)
		})
	}
}

func transactor(db *sqlitedb.DB) oauth.TxFunc {
	return func(ctx context.Context, name string, fn func(oauth.TxQuerier) error) error {
		return db.Tx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) })
	}
}

// txServer is a server on db that writes each change in one transaction and
// audits it into the audit table.
func txServer(t *testing.T, db *sqlitedb.DB, opts ...oauth.Option) *oauth.Server[scope] {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `CREATE TABLE audit (type TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	srv, err := oauth.New[scope](sqlstore.OAuth[scope](db), append([]oauth.Option{
		oauth.WithIssuer("https://auth.example.com"), oauth.WithDCR(0), oauth.WithConfidentialClients(),
		oauth.WithClock(func() time.Time { return oauthEpoch }), oauth.WithTransactor(transactor(db)),
		oauth.WithAuditTx(func(ctx context.Context, q oauth.TxQuerier, e oauth.Event) error {
			_, err := q.ExecContext(ctx, `INSERT INTO audit (type) VALUES (?)`, string(e.Type))
			return err
		}),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// snapshot is the content of the OAuth tables and the audit table.
func snapshot(t *testing.T, db *sqlitedb.DB) string {
	t.Helper()
	var sb strings.Builder
	for _, table := range []string{"auth_oauth_clients", "auth_oauth_requests", "auth_oauth_codes", "auth_oauth_grants", "auth_oauth_tokens", "audit"} {
		rows, err := db.Read().QueryContext(t.Context(), `SELECT * FROM `+table+` ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&sb, table)
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&sb, vals...)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return sb.String()
}

// Each of the five changes, with the audit row written beside it, is undone by
// a rollback of the caller's transaction and kept by a commit.
func TestOAuthTxRollback(t *testing.T) {
	t.Parallel()
	type change func(tx *sqlitedb.Tx) error
	exchange := func(t *testing.T, srv *oauth.Server[scope]) (authorization, *oauth.TokenResponse) {
		t.Helper()
		a := authorize(t, srv, "client_secret_basic")
		res, oerr := srv.Token(t.Context(), oauthIP, a.exchange(), a.clientAuth())
		if oerr != nil {
			t.Fatal(oerr)
		}
		return a, res
	}
	tests := []struct {
		name  string
		event oauth.EventType
		setup func(t *testing.T, srv *oauth.Server[scope]) change
	}{
		{"Decide", oauth.EventApproved, func(t *testing.T, srv *oauth.Server[scope]) change {
			t.Helper()
			reg, oerr := srv.Register(t.Context(), oauthIP, oauth.Registration{RedirectURIs: []string{oauthRedirect}})
			if oerr != nil {
				t.Fatal(oerr)
			}
			sum := sha256.Sum256([]byte(oauthVerifier))
			handle, oerr := srv.Authorize(t.Context(), oauthIP, oauth.AuthorizeParams{
				ResponseType: "code", ClientID: reg.ClientID, RedirectURI: oauthRedirect,
				CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
			})
			if oerr != nil {
				t.Fatal(oerr)
			}
			return func(tx *sqlitedb.Tx) error {
				_, err := srv.DecideTx(t.Context(), tx, handle, oauth.Decision[scope]{UserID: "alice", Approve: true, Payload: oauthScope(1)})
				return err
			}
		}},
		{"Token", oauth.EventTokenIssued, func(t *testing.T, srv *oauth.Server[scope]) change {
			t.Helper()
			a := authorize(t, srv, "client_secret_basic")
			req, oerr := srv.PrepareToken(t.Context(), oauthIP, a.exchange(), a.clientAuth())
			if oerr != nil {
				t.Fatal(oerr)
			}
			return func(tx *sqlitedb.Tx) error {
				res, err := srv.TokenTx(t.Context(), tx, req)
				if err == nil && res.Refused != nil {
					return res.Refused
				}
				return err
			}
		}},
		{"Revoke", oauth.EventRevoked, func(t *testing.T, srv *oauth.Server[scope]) change {
			t.Helper()
			a, tokens := exchange(t, srv)
			req, oerr := srv.PrepareRevoke(t.Context(), oauthIP, url.Values{"token": {tokens.RefreshToken}}, a.clientAuth())
			if oerr != nil {
				t.Fatal(oerr)
			}
			return func(tx *sqlitedb.Tx) error {
				_, err := srv.RevokeTx(t.Context(), tx, req)
				return err
			}
		}},
		{"RevokeGrant", oauth.EventRevoked, func(t *testing.T, srv *oauth.Server[scope]) change {
			t.Helper()
			exchange(t, srv)
			grants, err := srv.Grants(t.Context(), "alice")
			if err != nil || len(grants) != 1 {
				t.Fatalf("Grants = %v, %v", grants, err)
			}
			return func(tx *sqlitedb.Tx) error { return srv.RevokeGrantTx(t.Context(), tx, "alice", grants[0].ID) }
		}},
		{"RotateClientSecret", oauth.EventClientSecretRotated, func(t *testing.T, srv *oauth.Server[scope]) change {
			t.Helper()
			a := authorize(t, srv, "client_secret_basic")
			return func(tx *sqlitedb.Tx) error {
				_, err := srv.RotateClientSecretTx(t.Context(), tx, a.reg.ClientID, time.Hour)
				return err
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openTxDB(t)
			run := tt.setup(t, txServer(t, db))
			audited := func() (n int) {
				t.Helper()
				err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM audit WHERE type = ?`, string(tt.event)).Scan(&n)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			before, events := snapshot(t, db), audited()
			rollback := errors.New("roll back")
			err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
				if err := run(tx); err != nil {
					return err
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			if got := snapshot(t, db); got != before {
				t.Fatalf("after a rollback:\n%s\nbefore:\n%s", got, before)
			}
			// The same change still applies: the request is pending, the code unused.
			if err := db.Tx(ctx, "test", run); err != nil {
				t.Fatal(err)
			}
			if snapshot(t, db) == before {
				t.Error("the committed change left no trace")
			}
			if got := audited(); got != events+1 {
				t.Errorf("%d %s audit rows after the commit, want %d", got, tt.event, events+1)
			}
		})
	}
}

// Client authentication and its backoff on the same database stay outside the
// server's transaction, so they do not wait for the single writer it holds.
func TestOAuthTransactorWithSQLBackoff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openTxDB(t)
	if err := sqlstore.Install(ctx, db); err != nil {
		t.Fatal(err)
	}
	srv := txServer(t, db, oauth.WithLimits(oauth.Limits{ClientAuth: ratelimit.NewBackoff(sqlstore.Backoff(db))}))
	a := authorize(t, srv, "client_secret_basic")
	wrong := a.clientAuth()
	wrong.Secret = "wrong"
	if _, oerr := srv.Token(ctx, oauthIP, a.exchange(), wrong); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("Token with a wrong secret = %v, want invalid_client", oerr)
	}
	if count(t, db, "auth_login_throttle") == 0 {
		t.Fatal("the backoff did not use the database")
	}
	if _, oerr := srv.Token(ctx, oauthIP, a.exchange(), a.clientAuth()); oerr != nil {
		t.Fatalf("Token: %v", oerr)
	}
}

// With a transactor each exchange is one transaction, so of two parallel ones
// exactly one gets a token.
func TestOAuthTransactorSingleExchange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := txServer(t, openTxDB(t))
	a := authorize(t, srv, "")
	form := a.exchange()
	form.Set("client_id", a.reg.ClientID)
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, oerr := srv.Token(ctx, oauthIP, form, nil); oerr == nil {
				won.Add(1)
			} else if oerr.Code != oauth.CodeInvalidGrant {
				t.Errorf("Token: %v", oerr)
			}
		})
	}
	wg.Wait()
	if n := won.Load(); n != 1 {
		t.Fatalf("%d parallel exchanges succeeded, want 1", n)
	}
}
