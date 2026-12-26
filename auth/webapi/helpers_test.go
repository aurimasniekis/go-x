package webapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
	"github.com/aurimasniekis/go-x/ratelimit"
)

const goodPassword = "correct horse battery staple"

// testParams make Argon2id cheap so that tests can run in parallel.
var testParams = password.Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}

var (
	permRead  = rbac.Permission{Object: "account", Action: "read"}
	permWrite = rbac.Permission{Object: "account", Action: "manage"}
	permUsers = rbac.Permission{Object: "users", Action: "read"}
)

// grants is a mutable rbac.GrantLoader.
type grants struct {
	mu sync.Mutex
	g  []rbac.Grant
}

func (g *grants) set(subject string, role rbac.Role) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.g = append(g.g, rbac.Grant{Subject: subject, Role: role, Domain: "app"})
}

func (g *grants) clear() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.g = nil
}

func (g *grants) LoadGrants(context.Context) ([]rbac.Grant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]rbac.Grant(nil), g.g...), nil
}

// xorSealer is a test Sealer: it changes the bytes and binds the AAD.
type xorSealer struct{}

func (xorSealer) Seal(aad, p []byte) ([]byte, error) {
	out := append([]byte("sealed:"+string(aad)+":"), p...)
	for i := range p {
		out[len(out)-1-i] ^= 0x5a
	}
	return out, nil
}

func (xorSealer) Open(aad, s []byte) ([]byte, error) {
	prefix := []byte("sealed:" + string(aad) + ":")
	if !bytes.HasPrefix(s, prefix) {
		return nil, errors.New("sealer: wrong aad")
	}
	p := bytes.Clone(s[len(prefix):])
	for i := range p {
		p[i] ^= 0x5a
	}
	return p, nil
}

// env is one running service: the API mounted on a real HTTP server on
// loopback, with in-memory stores, a controllable clock and an audit sink.
type env struct {
	t        *testing.T
	srv      *httptest.Server
	api      *webapi.API
	users    *webapitest.MemoryStore
	grants   *grants
	rbac     *rbac.Engine
	sessions *session.Manager
	tokens   *token.Manager[webapi.TokenScope]
	sink     *audit.MemorySink
	hasher   *password.Hasher
	skew     atomic.Int64
	secret   []byte
	// wrapUsers, set by the mutate function of newEnv, replaces the store
	// the API sees (to inject failures).
	wrapUsers func(webapi.UserStore) webapi.UserStore
}

func (e *env) now() time.Time {
	return time.Now().Add(time.Duration(e.skew.Load())).Truncate(time.Second)
}

func (e *env) advance(d time.Duration) { e.skew.Add(int64(d)) }

func newEnv(t *testing.T, mutate func(*env, *[]webapi.Option)) *env {
	t.Helper()
	e := &env{t: t, users: &webapitest.MemoryStore{}, grants: &grants{}, sink: &audit.MemorySink{}}
	// The server exists before the API: PublicURL is the origin it compares requests against.
	e.srv = httptest.NewUnstartedServer(nil)
	pub := "http://" + e.srv.Listener.Addr().String()

	ctx := context.Background()
	policy := rbac.Policy{
		Roles: map[rbac.Role][]rbac.Permission{
			"member": {permRead, permWrite},
			"admin":  {{Object: rbac.Wildcard, Action: rbac.Wildcard}},
		},
		Order: []rbac.Role{"member", "admin"},
	}
	var err error
	if e.rbac, err = rbac.New(ctx, policy, e.grants); err != nil {
		t.Fatal(err)
	}
	if e.sessions, err = session.NewManager(session.NewMemoryStore(), session.WithClock(e.now)); err != nil {
		t.Fatal(err)
	}
	if e.tokens, err = token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), token.NewMemoryStore[webapi.TokenScope](), token.WithClock(e.now)); err != nil {
		t.Fatal(err)
	}
	if e.hasher, err = password.New(password.WithParams(testParams)); err != nil {
		t.Fatal(err)
	}
	e.secret = bytes.Repeat([]byte("k"), 32)
	e.users.OnCreate = func(u webapi.User) { e.grants.set(u.ID, "member") }

	opts := []webapi.Option{
		webapi.WithClock(e.now),
		webapi.WithRecorder(audit.New(e.sink)),
		webapi.WithLogger(slog.New(slog.NewTextHandler(testLog{t}, nil))),
		webapi.WithThrottle(ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(e.now), ratelimit.WithFree(1000))),
	}
	if mutate != nil {
		mutate(e, &opts)
	}
	var users webapi.UserStore = e.users
	if e.wrapUsers != nil {
		users = e.wrapUsers(users)
	}
	e.api, err = webapi.New(webapi.Config{
		PublicURL: pub, Users: users, Sessions: e.sessions, RBAC: e.rbac, Domain: "app",
		RecoveryKey: e.secret, Hasher: e.hasher, Tokens: e.tokens,
	}, opts...)
	if err != nil {
		t.Fatalf("webapi.New: %v", err)
	}

	mux := http.NewServeMux()
	e.api.Mount(mux)
	// A service route behind the bearer chain: no cookies, no CSRF.
	mux.Handle("/api/whoami", e.api.Bearer()(e.api.RequirePermission(permRead)(http.HandlerFunc(whoami))))
	mux.Handle("POST /api/write", e.api.Bearer()(e.api.RequirePermission(permWrite)(http.HandlerFunc(whoami))))
	// A service route behind the browser chain and a step-up guard.
	mux.Handle("POST /app/sensitive", e.api.Browser()(e.api.RequireRecent(false)(http.HandlerFunc(whoami))))
	// Routes both browsers and API clients call.
	both := e.api.Authenticate()(e.api.RequireAuth(http.HandlerFunc(whoami)))
	mux.Handle("/api/both", both)
	mux.Handle("GET /app/plain", e.api.Browser()(e.api.RequireAuth(http.HandlerFunc(whoami))))
	mux.Handle("GET /app/users", e.api.Browser()(e.api.RequirePermission(permUsers)(http.HandlerFunc(whoami))))
	e.srv.Config.Handler = mux
	e.srv.Start()
	t.Cleanup(e.srv.Close)
	return e
}

func whoami(w http.ResponseWriter, r *http.Request) {
	p, ok := webapi.PrincipalFrom(r.Context())
	if !ok {
		http.Error(w, "no principal", http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"user_id": p.UserID, "permissions": p.Permissions, "token": p.FromToken()})
}

type testLog struct{ t *testing.T }

func (w testLog) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(string(bytes.TrimSpace(p)))
	return len(p), nil
}

// addUser creates a password user with a role.
func (e *env) addUser(name string, role rbac.Role) webapi.User {
	e.t.Helper()
	hash, err := e.hasher.Hash(context.Background(), goodPassword)
	if err != nil {
		e.t.Fatal(err)
	}
	u := webapi.User{ID: "id-" + name, Username: name, DisplayName: name + " Example", PasswordHash: hash}
	e.users.Add(u)
	e.grants.set(u.ID, role)
	if err := e.rbac.Reload(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	return u
}

// totpCode makes the current code for a secret on the test clock, plus a
// number of whole steps.
func (e *env) totpCode(secret []byte, plus int64) string {
	var t otp.TOTP
	return t.Code(secret, t.Step(e.now())+plus)
}

// client is a browser: it keeps cookies, never follows redirects and
// remembers the CSRF token of the last session document it saw.
type client struct {
	t    *testing.T
	e    *env
	hc   *http.Client
	csrf string
	// noOrigin makes the client send neither Origin nor Sec-Fetch-Site.
	noOrigin bool
}

type resp struct {
	Status int
	Header http.Header
	Raw    []byte
}

func (r resp) json() map[string]any {
	var m map[string]any
	_ = json.Unmarshal(r.Raw, &m)
	return m
}

// list returns the JSON array member key.
func (r resp) list(key string) []any {
	v, _ := r.json()[key].([]any)
	return v
}

// str returns the JSON string member key.
func (r resp) str(key string) string {
	v, _ := r.json()[key].(string)
	return v
}

func (r resp) code() string {
	c := r.str("code")
	return c
}

func (e *env) newClient() *client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &client{t: e.t, e: e, hc: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type reqOpt func(*http.Request)

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

func (c *client) do(method, path string, body any, opts ...reqOpt) resp {
	c.t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, c.e.srv.URL+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && !c.noOrigin {
		req.Header.Set("Origin", c.e.srv.URL)
	}
	if method != http.MethodGet && c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	for _, o := range opts {
		o(req)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Header: res.Header, Raw: raw}
	if tok := out.str("csrf_token"); tok != "" {
		c.csrf = tok
	}
	if me, ok := out.json()["me"].(map[string]any); ok {
		if tok, ok := me["csrf_token"].(string); ok && tok != "" {
			c.csrf = tok
		}
	}
	return out
}

func (c *client) get(path string) resp { c.t.Helper(); return c.do(http.MethodGet, path, nil) }
func (c *client) post(path string, body any) resp {
	c.t.Helper()
	return c.do(http.MethodPost, path, body)
}

func (c *client) delete(path string) resp { c.t.Helper(); return c.do(http.MethodDelete, path, nil) }

func (c *client) postEmpty(path string) resp { c.t.Helper(); return c.do(http.MethodPost, path, nil) }

func (c *client) cookieValue(name string) string {
	u, _ := url.Parse(c.e.srv.URL)
	for _, ck := range c.hc.Jar.Cookies(u) {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

// login signs in and requires a full session.
func (c *client) login(name string) resp {
	c.t.Helper()
	r := c.post("/auth/login", map[string]string{"username": name, "password": goodPassword})
	if r.Status != http.StatusOK {
		c.t.Fatalf("login %s: %d %s", name, r.Status, r.Raw)
	}
	return r
}

func (c *client) wantStatus(r resp, status int, code string) {
	c.t.Helper()
	if r.Status != status || (code != "" && r.code() != code) {
		c.t.Fatalf("got %d code=%q body=%s, want %d code=%q", r.Status, r.code(), r.Raw, status, code)
	}
}

// enableTOTP enrolls and confirms two-factor for the signed-in user and
// returns the secret and the recovery codes.
func (c *client) enableTOTP() (secret []byte, codes []string) {
	c.t.Helper()
	r := c.postEmpty("/auth/2fa/enroll")
	c.wantStatus(r, http.StatusOK, "")
	enc := r.str("secret")
	secret, err := otp.DecodeSecret(enc)
	if err != nil {
		c.t.Fatal(err)
	}
	r = c.post("/auth/2fa/confirm", map[string]string{"code": c.e.totpCode(secret, 0)})
	c.wantStatus(r, http.StatusOK, "")
	list := r.list("recovery_codes")
	for _, v := range list {
		s, _ := v.(string)
		codes = append(codes, s)
	}
	return secret, codes
}

func (e *env) actions() []string {
	var out []string
	evs := e.sink.Events()
	for i := range evs {
		out = append(out, evs[i].Action+":"+string(evs[i].Outcome))
	}
	return out
}

var _ = oidc.SanitizeReturnTo
