package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238 authenticator codes are HMAC-SHA-1
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/config"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// testParams make Argon2id cheap (1 MiB, one pass) so that tests can run in parallel.
var testParams = password.Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}

// env is one running app: a real HTTP server on loopback, a temporary SQLite
// database and an in-memory audit sink.
type env struct {
	t    *testing.T
	app  *App
	srv  *httptest.Server
	sink *audit.MemorySink

	skew atomic.Int64 // seconds the TOTP clock is ahead of the real one
}

// newEnv starts the app. mutate adjusts the settings; opts are passed to the OIDC client.
func newEnv(t *testing.T, mutate func(*Settings), opts ...oidc.Option) *env {
	t.Helper()
	// The server must exist before the app: PublicURL is the origin the
	// app compares requests against.
	srv := httptest.NewUnstartedServer(nil)
	set := Settings{
		PublicURL: "http://" + srv.Listener.Addr().String(),
		SecretKey: config.NewSecret("0123456789abcdef0123456789abcdef-test-only"),
	}
	set.OIDC.Name = "SSO"
	if mutate != nil {
		mutate(&set)
	}
	e := &env{t: t, srv: srv, sink: &audit.MemorySink{}}
	app, err := newApp(context.Background(), Deps{
		DB:              sqlitetest.Open(t),
		Settings:        set,
		Logger:          slog.New(slog.NewTextHandler(testLog{t}, nil)),
		AuditSink:       e.sink,
		OIDCOptions:     opts,
		Now:             e.now,
		PasswordOptions: []password.Option{password.WithParams(testParams)},
	})
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	e.app = app
	srv.Config.Handler = app.Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return e
}

// testLog sends the app's log lines to the test log.
type testLog struct{ t *testing.T }

func (w testLog) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

// now is the clock of the TOTP checks; advance moves it. Codes are valid for
// one 30-second step, so a test that needs "the next code" moves the clock
// instead of waiting.
func (e *env) now() time.Time { return time.Now().Add(time.Duration(e.skew.Load()) * time.Second) }

func (e *env) advance(d time.Duration) { e.skew.Add(int64(d / time.Second)) }

// client is a browser: it keeps cookies, never follows redirects (tests look
// at them) and remembers the last CSRF token it saw in a page.
type client struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
}

type response struct {
	Status int
	Body   string
	Header http.Header
}

// Location is the redirect target, if any.
func (r response) Location() string { return r.Header.Get("Location") }

func (e *env) newClient() *client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &client{t: e.t, base: e.srv.URL, hc: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

var csrfRE = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func (c *client) send(req *http.Request) response {
	c.t.Helper()
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if m := csrfRE.FindSubmatch(body); m != nil {
		c.csrf = string(m[1])
	}
	return response{Status: resp.StatusCode, Body: string(body), Header: resp.Header}
}

func (c *client) get(path string) response {
	c.t.Helper()
	req, _ := http.NewRequestWithContext(c.t.Context(), http.MethodGet, c.base+path, nil)
	return c.send(req)
}

// postRaw sends a form exactly as given, with the Origin a browser would send.
func (c *client) postRaw(path string, form url.Values, origin string) response {
	c.t.Helper()
	req, _ := http.NewRequestWithContext(c.t.Context(), http.MethodPost, c.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return c.send(req)
}

// post sends a form like the page would: same origin and the CSRF token.
func (c *client) post(path string, form url.Values) response {
	c.t.Helper()
	if form.Get(csrfField) == "" && c.csrf != "" {
		form.Set(csrfField, c.csrf)
	}
	return c.postRaw(path, form, c.base)
}

func (c *client) api(token, path string) response {
	c.t.Helper()
	req, _ := http.NewRequestWithContext(c.t.Context(), http.MethodGet, c.base+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.send(req)
}

const testPassword = "correct horse battery"

// signup registers a user and fails the test unless it lands on /account.
func (c *client) signup(username string) {
	c.t.Helper()
	c.get("/signup")
	r := c.post("/signup", url.Values{"username": {username}, "password": {testPassword}})
	if r.Status != http.StatusSeeOther || r.Location() != "/account" {
		c.t.Fatalf("signup %s: %d %q\n%s", username, r.Status, r.Location(), r.Body)
	}
	c.get("/account") // learn the CSRF token
}

func (c *client) login(username, pw string) response {
	c.t.Helper()
	c.get("/login")
	return c.post("/login", url.Values{"username": {username}, "password": {pw}})
}

func (c *client) logout() {
	c.t.Helper()
	if r := c.post("/logout", url.Values{}); r.Status != http.StatusSeeOther {
		c.t.Fatalf("logout: %d", r.Status)
	}
}

func want(t *testing.T, r response, status int) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status = %d, want %d; location %q\n%s", r.Status, status, r.Location(), r.Body)
	}
}

// totpAt computes the RFC 6238 code (6 digits, 30 s, SHA-1) an authenticator
// app would show at time at. auth/otp only verifies codes, so tests need their own.
func totpAt(t *testing.T, secret []byte, at time.Time) string {
	t.Helper()
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/30))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}

var secretRE = regexp.MustCompile(`Setup key: <code>([A-Z2-7]+)</code>`)

// secretFrom reads the base32 setup key from the two-factor page.
func secretFrom(t *testing.T, body string) []byte {
	t.Helper()
	m := secretRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no setup key in page:\n%s", body)
	}
	secret, err := otp.DecodeSecret(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// actions lists the audit events written so far as "action/outcome".
func (e *env) actions() []string {
	events := e.sink.Events()
	out := make([]string, len(events))
	for i := range events {
		out[i] = events[i].Action + "/" + string(events[i].Outcome)
	}
	return out
}

func (e *env) hasAction(want string) bool {
	return slices.Contains(e.actions(), want)
}
