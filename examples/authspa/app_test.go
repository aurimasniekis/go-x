package main

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

var testSecret = bytes.Repeat([]byte("s"), 32)

// cheap makes Argon2id fast enough for tests.
func cheap(t *testing.T) *password.Hasher {
	t.Helper()
	h, err := password.New(password.WithParams(password.Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// modes are the two ways to run the example: everything in memory, or in a
// SQLite file through auth/sqlstore. Every flow test runs in both.
func modes(t *testing.T) map[string]func() string {
	t.Helper()
	dir := t.TempDir()
	return map[string]func() string{
		"memory": func() string { return "" },
		"sqlite": func() string { return filepath.Join(dir, "authspa.db") },
	}
}

// server runs an app behind an httptest server whose address is the app's
// public URL. Swapping the handler lets a test "restart" the app.
type server struct {
	t   *testing.T
	srv *httptest.Server
	cur atomic.Pointer[App]
}

func newServer(t *testing.T, database string) *server {
	t.Helper()
	s := &server{t: t}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.cur.Load().Handler().ServeHTTP(w, r)
	}))
	s.start(database)
	s.srv.Start()
	t.Cleanup(func() {
		s.srv.Close()
		_ = s.cur.Load().Close()
	})
	return s
}

func (s *server) start(database string) {
	s.t.Helper()
	app, err := newApp(s.t.Context(), Config{
		PublicURL: "http://" + s.srv.Listener.Addr().String(),
		Database:  database, Secret: testSecret, Hasher: cheap(s.t),
	})
	if err != nil {
		s.t.Fatal(err)
	}
	s.cur.Store(app)
}

// browser is a client with a cookie jar that sends the CSRF header the way
// the page does: the token of the last response that carried one.
type browser struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
}

func newBrowser(t *testing.T, s *server) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, base: s.srv.URL, hc: &http.Client{Jar: jar}}
}

// call sends a request and returns the status and decoded JSON document.
// withCSRF is false for the one request that shows the missing header.
func (b *browser) call(method, path string, body any, withCSRF bool) (int, map[string]any) {
	b.t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(b.t.Context(), method, b.base+path, rd)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", b.base) // browsers send it on unsafe requests
	if withCSRF && b.csrf != "" && method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", b.csrf)
	}
	res, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var doc map[string]any
	_ = json.NewDecoder(res.Body).Decode(&doc)
	for _, m := range []map[string]any{doc, sub(doc, "me")} {
		if tok, _ := m["csrf_token"].(string); tok != "" {
			b.csrf = tok
		}
	}
	return res.StatusCode, doc
}

func sub(doc map[string]any, key string) map[string]any {
	m, _ := doc[key].(map[string]any)
	return m
}

// do is call with the CSRF header and a wanted status.
func (b *browser) do(method, path string, body any, want int) map[string]any {
	b.t.Helper()
	status, doc := b.call(method, path, body, true)
	if status != want {
		b.t.Fatalf("%s %s = %d %v, want %d", method, path, status, doc, want)
	}
	return doc
}

// wantProblem expects an RFC 9457 problem with the given status and code.
func (b *browser) wantProblem(method, path string, body any, withCSRF bool, status int, code string) {
	b.t.Helper()
	got, doc := b.call(method, path, body, withCSRF)
	if got != status || doc["code"] != code {
		b.t.Fatalf("%s %s = %d %v, want %d %s", method, path, got, doc, status, code)
	}
}

func (b *browser) login(password string) map[string]any {
	b.t.Helper()
	return b.do(http.MethodPost, "/auth/login", map[string]string{"username": demoUser, "password": password}, http.StatusOK)
}

// code makes the authenticator code of a base32 secret, a number of whole
// time steps from now.
func code(t *testing.T, secret string, plus int64) string {
	t.Helper()
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	var tp otp.TOTP
	return tp.Code(raw, tp.Step(time.Now())+plus)
}

func TestSignInFlows(t *testing.T) {
	t.Parallel()
	for name, database := range modes(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBrowser(t, newServer(t, database()))

			// Nobody is signed in yet: /me says so and the service's routes refuse.
			if me := b.do(http.MethodGet, "/auth/me", nil, http.StatusOK); me["authenticated"] != false {
				t.Fatalf("me = %v", me)
			}
			b.wantProblem(http.MethodGet, "/api/notes", nil, true, http.StatusUnauthorized, "unauthenticated")

			// Sign in without a second factor.
			b.wantProblem(http.MethodPost, "/auth/login", map[string]string{"username": demoUser, "password": "wrong"}, true,
				http.StatusUnauthorized, "invalid_credentials")
			if me := b.login(demoPassword); me["mfa_required"] != false || me["limited"] != false || b.csrf == "" {
				t.Fatalf("login = %v", me)
			}

			// The CSRF header: an unsafe request without it is refused, with it it works.
			b.wantProblem(http.MethodPost, "/api/notes", map[string]string{"text": "hello"}, false, http.StatusForbidden, "csrf_failed")
			b.do(http.MethodPost, "/api/notes", map[string]string{"text": "hello"}, http.StatusCreated)
			if got, _ := b.do(http.MethodGet, "/api/notes", nil, http.StatusOK)["notes"].([]any); len(got) != 1 {
				t.Fatalf("notes = %v", got)
			}

			// Turn two-factor on: enroll (step-up fresh), confirm, keep the recovery codes.
			enroll := b.do(http.MethodPost, "/auth/2fa/enroll", nil, http.StatusOK)
			secret, _ := enroll["secret"].(string)
			if uri, _ := enroll["otpauth_uri"].(string); !strings.HasPrefix(uri, "otpauth://totp/") {
				t.Fatalf("enroll = %v", enroll)
			}
			// Keep the code the confirmation used: the replay below sends exactly this one.
			spent := code(t, secret, 0)
			confirmed := b.do(http.MethodPost, "/auth/2fa/confirm", map[string]string{"code": spent}, http.StatusOK)
			recovery, _ := confirmed["recovery_codes"].([]any)
			if len(recovery) < 2 {
				t.Fatalf("recovery codes = %v", recovery)
			}
			b.do(http.MethodPost, "/auth/logout", nil, http.StatusNoContent)
			b.wantProblem(http.MethodGet, "/api/notes", nil, true, http.StatusUnauthorized, "unauthenticated")

			// Sign in with TOTP: the password opens a limited session only.
			if me := b.login(demoPassword); me["mfa_required"] != true || me["limited"] != true {
				t.Fatalf("login with 2FA on = %v", me)
			}
			b.wantProblem(http.MethodGet, "/api/notes", nil, true, http.StatusUnauthorized, "mfa_required")
			// The step the confirmation used is spent: replaying that same code fails, whatever the clock says now.
			b.wantProblem(http.MethodPost, "/auth/login/2fa", map[string]string{"code": spent}, true, http.StatusUnauthorized, "invalid_code")
			// The code of the next step is valid: it is past the spent one and within skew of the server's clock.
			if me := b.do(http.MethodPost, "/auth/login/2fa", map[string]string{"code": code(t, secret, 1)}, http.StatusOK); me["limited"] != false {
				t.Fatalf("2fa = %v", me)
			}
			b.do(http.MethodGet, "/api/notes", nil, http.StatusOK)
			b.do(http.MethodPost, "/auth/logout", nil, http.StatusNoContent)

			// Sign in with a recovery code: it works once.
			b.login(demoPassword)
			firstCode, _ := recovery[0].(string)
			first := map[string]string{"recovery_code": firstCode}
			b.do(http.MethodPost, "/auth/login/2fa", first, http.StatusOK)
			b.do(http.MethodPost, "/auth/logout", nil, http.StatusNoContent)
			b.login(demoPassword)
			b.wantProblem(http.MethodPost, "/auth/login/2fa", first, true, http.StatusUnauthorized, "invalid_code")
		})
	}
}

// A database keeps sessions across a restart; memory forgets them.
func TestRestart(t *testing.T) {
	t.Parallel()
	for name, database := range modes(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := database()
			s := newServer(t, db)
			b := newBrowser(t, s)
			b.login(demoPassword)
			b.do(http.MethodPost, "/api/notes", map[string]string{"text": "x"}, http.StatusCreated)

			if err := s.cur.Load().Close(); err != nil {
				t.Fatal(err)
			}
			s.start(db)

			status, doc := b.call(http.MethodGet, "/auth/me", nil, true)
			if status != http.StatusOK {
				t.Fatalf("me = %d %v", status, doc)
			}
			if got, want := doc["authenticated"] == true, db != ""; got != want {
				t.Fatalf("authenticated after restart = %v, want %v", got, want)
			}
		})
	}
}

func TestStaticFiles(t *testing.T) {
	t.Parallel()
	b := newBrowser(t, newServer(t, ""))
	for path, want := range map[string]string{"/": "<title>authspa</title>", "/app.js": "X-CSRF-Token", "/totp.js": "HMAC"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, b.base+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		res, err := b.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("GET %s = %d, want a page containing %q", path, res.StatusCode, want)
		}
		if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("GET %s: Content-Security-Policy = %q", path, res.Header.Get("Content-Security-Policy"))
		}
	}
}

// seedable lets webapitest.Run create users with chosen IDs.
type seedable struct {
	sqlUsers
	t *testing.T
}

func (s seedable) Add(u webapi.User) {
	s.t.Helper()
	err := s.db.Tx(s.t.Context(), "test.seed", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(s.t.Context(), `INSERT INTO users (id, username, display_name, password_hash, totp_secret, totp_enabled, totp_last_step, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, u.ID, u.Username, u.DisplayName, u.PasswordHash, u.TOTPSecret, u.TOTPEnabled, u.TOTPLastStep, tx.NowMillis())
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
}

func TestSQLUsersConformance(t *testing.T) {
	t.Parallel()
	webapitest.Run(t, func(t *testing.T) webapitest.Seeder {
		t.Helper()
		db, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "users.db"), sqlitedb.WithLock())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		users, err := newSQLUsers(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return seedable{users, t}
	})
}

func TestNewAppRejectsWeakSecret(t *testing.T) {
	t.Parallel()
	if _, err := newApp(t.Context(), Config{PublicURL: "http://localhost:8080", Secret: []byte("short")}); err == nil {
		t.Fatal("newApp accepted a short secret")
	}
}

func TestRunStopsWithContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	cfg := Config{PublicURL: "http://localhost:8080", Secret: testSecret, Hasher: cheap(t)}
	if err := run(ctx, cfg, "127.0.0.1:0", slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("run = %v", err)
	}
}
