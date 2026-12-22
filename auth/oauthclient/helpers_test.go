package oauthclient_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/auth/oauthclient"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

const owner = "user-1"

// provider is a fake authorization server with one-time refresh tokens.
type provider struct {
	srv *httptest.Server

	mu         sync.Mutex
	n          int
	challenges map[string]string // code -> PKCE challenge
	refresh    map[string]bool   // valid refresh tokens
	refreshes  []string          // refresh tokens presented
	revoked    []string
	basicAuth  []bool
	// fail is consulted before a refresh; a non-zero status answers it.
	fail       func(call int) (status int, body string)
	failRevoke int
	// onRefresh runs, without the lock, while a refresh is being served.
	onRefresh   func()
	expiresIn   int
	noRefresh   bool
	keepRefresh bool
	scope       string
}

func newProvider(tb testing.TB) *provider {
	tb.Helper()
	p := &provider{challenges: map[string]string{}, refresh: map[string]bool{}, expiresIn: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("POST /revoke", p.revoke)
	p.srv = httptest.NewServer(mux)
	tb.Cleanup(p.srv.Close)
	return p
}

func (p *provider) config() *oauth2.Config {
	return &oauth2.Config{
		ClientID: "app", ClientSecret: "app-secret", RedirectURL: "https://app.example.com/callback",
		Scopes:   []string{"read", "write"},
		Endpoint: oauth2.Endpoint{AuthURL: p.srv.URL + "/authorize", TokenURL: p.srv.URL + "/token"},
	}
}

// authorize plays the user agreeing: it returns the callback query for the
// URL from Connect.
func (p *provider) authorize(tb testing.TB, authURL string) url.Values {
	tb.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		tb.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		tb.Fatalf("authorization URL without PKCE or state: %s", authURL)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	code := fmt.Sprintf("code-%d", p.n)
	p.challenges[code] = q.Get("code_challenge")
	return url.Values{"code": {code}, "state": {q.Get("state")}}
}

func (p *provider) issue(w http.ResponseWriter, rotate bool) {
	p.n++
	body := fmt.Sprintf(`{"access_token":"access-%d","token_type":"bearer"`, p.n)
	if p.expiresIn > 0 {
		body += fmt.Sprintf(`,"expires_in":%d`, p.expiresIn)
	}
	if rotate && !p.noRefresh {
		rt := fmt.Sprintf("refresh-%d", p.n)
		p.refresh[rt] = true
		body += fmt.Sprintf(`,"refresh_token":%q`, rt)
	}
	if p.scope != "" {
		body += fmt.Sprintf(`,"scope":%q`, p.scope)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, body+"}")
}

func oauthError(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, body)
}

const invalidGrant = `{"error":"invalid_grant","error_description":"revoked"}`

func (p *provider) token(w http.ResponseWriter, r *http.Request) {
	grant := r.PostFormValue("grant_type")
	_, _, basic := r.BasicAuth()
	p.mu.Lock()
	p.basicAuth = append(p.basicAuth, basic)
	hook := p.onRefresh
	p.mu.Unlock()
	if grant == "refresh_token" && hook != nil {
		hook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch grant {
	case "authorization_code":
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		want := p.challenges[r.PostFormValue("code")]
		if want == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != want {
			oauthError(w, http.StatusBadRequest, invalidGrant)
			return
		}
		delete(p.challenges, r.PostFormValue("code"))
		p.issue(w, true)
	case "refresh_token":
		rt := r.PostFormValue("refresh_token")
		p.refreshes = append(p.refreshes, rt)
		if p.fail != nil {
			if status, body := p.fail(len(p.refreshes)); status != 0 {
				if status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "2")
				}
				oauthError(w, status, body)
				return
			}
		}
		if !p.refresh[rt] {
			oauthError(w, http.StatusBadRequest, invalidGrant)
			return
		}
		if !p.keepRefresh {
			delete(p.refresh, rt)
		}
		p.issue(w, !p.keepRefresh)
	default:
		oauthError(w, http.StatusBadRequest, `{"error":"unsupported_grant_type"}`)
	}
}

func (p *provider) revoke(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failRevoke != 0 {
		w.WriteHeader(p.failRevoke)
		return
	}
	p.revoked = append(p.revoked, r.PostFormValue("token_type_hint")+":"+r.PostFormValue("token"))
}

func (p *provider) set(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn()
}

func (p *provider) refreshed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.refreshes...)
}

// testClock moves only when told; its timers fire at once and are recorded.
type testClock struct {
	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
}

func newClock() *testClock {
	return &testClock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *testClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.delays = append(c.delays, d)
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

func (c *testClock) slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.delays...)
}

func newSealer(tb testing.TB) keyring.Sealer {
	tb.Helper()
	kek, err := keyring.NewLocalWrapper(keyring.GenerateKEK())
	if err != nil {
		tb.Fatal(err)
	}
	kr, err := keyring.Load(tb.Context(), keyring.NewMemoryStore(), kek, []keyring.Purpose{"oauth"})
	if err != nil {
		tb.Fatal(err)
	}
	return kr.Sealer("oauth")
}

func newDB(tb testing.TB) (*sqlitedb.DB, string) {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "app.db")
	db, err := sqlitedb.Open(tb.Context(), path)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	return db, path
}

func newSQLiteStore(tb testing.TB) oauthclient.Store {
	tb.Helper()
	db, _ := newDB(tb)
	if err := oauthclient.Install(tb.Context(), db); err != nil {
		tb.Fatal(err)
	}
	st, err := oauthclient.NewSQLiteStore(db)
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

// stores lists the Store implementations every scenario runs over.
func stores() map[string]func(testing.TB) oauthclient.Store {
	return map[string]func(testing.TB) oauthclient.Store{
		"memory": func(testing.TB) oauthclient.Store { return oauthclient.NewMemoryStore() },
		"sqlite": newSQLiteStore,
	}
}

type env struct {
	m      *oauthclient.Manager
	p      *provider
	clock  *testClock
	store  oauthclient.Store
	sealer keyring.Sealer
}

func newEnv(tb testing.TB, store oauthclient.Store, opts ...oauthclient.Option) *env {
	tb.Helper()
	e := &env{p: newProvider(tb), clock: newClock(), store: store, sealer: newSealer(tb)}
	e.m = e.manager(tb, store, opts...)
	return e
}

func (e *env) manager(tb testing.TB, store oauthclient.Store, opts ...oauthclient.Option) *oauthclient.Manager {
	tb.Helper()
	all := append([]oauthclient.Option{
		oauthclient.WithClock(e.clock),
		oauthclient.WithRevocationURL(e.p.srv.URL + "/revoke"),
	}, opts...)
	m, err := oauthclient.New(e.p.config(), store, e.sealer, all...)
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

func (e *env) connect(tb testing.TB, who string) {
	tb.Helper()
	u, err := e.m.Connect(context.Background(), who)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := e.m.Callback(context.Background(), who, e.p.authorize(tb, u)); err != nil {
		tb.Fatal(err)
	}
}

func (e *env) token(tb testing.TB) string {
	tb.Helper()
	tok, err := e.m.Token(context.Background(), owner)
	if err != nil {
		tb.Fatal(err)
	}
	if tok.RefreshToken != "" {
		tb.Fatal("Token handed out the refresh token")
	}
	return tok.AccessToken
}

// flaky fails writes of a Store while broken.
type flaky struct {
	oauthclient.Store

	mu     sync.Mutex
	broken map[string]int // method -> remaining failures
}

var errBroken = errors.New("store is broken")

func (f *flaky) set(method string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken == nil {
		f.broken = map[string]int{}
	}
	f.broken[method] = n
}

func (f *flaky) fail(method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken[method] == 0 {
		return nil
	}
	f.broken[method]--
	return errBroken
}

func (f *flaky) Get(ctx context.Context, p, o string) (oauthclient.Record, error) {
	if err := f.fail("get"); err != nil {
		return oauthclient.Record{}, err
	}
	return f.Store.Get(ctx, p, o)
}

func (f *flaky) Put(ctx context.Context, r oauthclient.Record) error {
	if err := f.fail("put"); err != nil {
		return err
	}
	return f.Store.Put(ctx, r)
}

func (f *flaky) Replace(ctx context.Context, r oauthclient.Record, old string) error {
	if err := f.fail("replace"); err != nil {
		return err
	}
	// "ambiguous" commits and still reports a failure.
	if err := f.fail("ambiguous"); err != nil {
		if rerr := f.Store.Replace(ctx, r, old); rerr != nil {
			return rerr
		}
		return err
	}
	return f.Store.Replace(ctx, r, old)
}

func (f *flaky) Delete(ctx context.Context, p, o string) error {
	if err := f.fail("delete"); err != nil {
		return err
	}
	return f.Store.Delete(ctx, p, o)
}

func (f *flaky) PutFlow(ctx context.Context, fl oauthclient.Flow) error {
	if err := f.fail("putflow"); err != nil {
		return err
	}
	return f.Store.PutFlow(ctx, fl)
}
