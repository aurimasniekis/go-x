package session_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

func TestCookie(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		c      session.Cookie
		full   string
		maxAge int
		secure bool
		same   http.SameSite
	}{
		{"zero", session.Cookie{}, "session", 0, false, http.SameSiteLaxMode},
		{"secure", session.Cookie{Name: "acme_session", Secure: true}, "__Host-acme_session", 0, true, http.SameSiteLaxMode},
		{"max age", session.Cookie{Name: "s", MaxAge: 90 * time.Minute, SameSite: http.SameSiteStrictMode}, "s", 5400, false, http.SameSiteStrictMode},
		{"sub-second max age", session.Cookie{MaxAge: time.Millisecond}, "session", 1, false, http.SameSiteLaxMode},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.c.FullName(); got != c.full {
				t.Errorf("FullName = %q, want %q", got, c.full)
			}
			hc := c.c.New("tok")
			if hc.Name != c.full || hc.Value != "tok" || hc.Path != "/" || hc.Domain != "" || !hc.HttpOnly ||
				hc.Secure != c.secure || hc.SameSite != c.same || hc.MaxAge != c.maxAge {
				t.Errorf("New = %+v", hc)
			}
			cl := c.c.Clear()
			if cl.Name != c.full || cl.Value != "" || cl.MaxAge != -1 || cl.Path != "/" || cl.Secure != c.secure {
				t.Errorf("Clear = %+v", cl)
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			if _, ok := c.c.Value(r); ok {
				t.Error("Value without a cookie reported one")
			}
			r.AddCookie(hc)
			if v, ok := c.c.Value(r); !ok || v != "tok" {
				t.Errorf("Value = %q, %v", v, ok)
			}
		})
	}
	// A cookie without the prefix is not read as a secure one.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: "acme_session", Value: "tossed"}) //nolint:gosec // a request cookie, as an attacker would plant it
	if _, ok := (session.Cookie{Name: "acme_session", Secure: true}).Value(r); ok {
		t.Error("secure cookie read from an unprefixed name")
	}
}

func TestSameOrigin(t *testing.T) {
	t.Parallel()
	const public = "https://app.example.com"
	cases := []struct {
		name     string
		public   string
		origin   []string
		site     string
		loopback bool
		want     bool
	}{
		{"origin matches", public, []string{"https://app.example.com"}, "", false, true},
		{"configured with slash", public + "/", []string{"https://app.example.com"}, "", false, true},
		{"default port and case", public, []string{"HTTPS://App.Example.COM:443"}, "", false, true},
		{"other host", public, []string{"https://evil.example"}, "same-origin", false, false},
		{"suffix host", public, []string{"https://app.example.com.evil.example"}, "", false, false},
		{"subdomain", public, []string{"https://x.app.example.com"}, "", false, false},
		{"other scheme", public, []string{"http://app.example.com"}, "", false, false},
		{"other port", public, []string{"https://app.example.com:8443"}, "", false, false},
		{"null", public, []string{"null"}, "same-origin", false, false},
		{"with path", public, []string{"https://app.example.com/x"}, "", false, false},
		{"with userinfo", public, []string{"https://u@app.example.com"}, "", false, false},
		{"empty fragment", public, []string{"https://app.example.com#"}, "", false, false},
		{"empty port", public, []string{"https://app.example.com:"}, "", false, false},
		{"empty query", public, []string{"https://app.example.com?"}, "", false, false},
		{"escaped host", public, []string{"https://app%2Eexample.com"}, "", false, false},
		{"space", public, []string{" https://app.example.com"}, "", false, false},
		{"two origins", public, []string{"https://app.example.com", "https://app.example.com"}, "", false, false},
		{"fetch site same-origin", public, nil, "same-origin", false, true},
		{"fetch site same-site", public, nil, "same-site", false, false},
		{"fetch site cross-site", public, nil, "cross-site", false, false},
		{"fetch site none", public, nil, "none", false, false},
		{"no headers", public, nil, "", false, false},
		{"bad public origin", "app.example.com", []string{"https://app.example.com"}, "", false, false},
		{"public origin with path", "https://app.example.com/app", []string{"https://app.example.com"}, "", false, false},
		{"ftp public origin", "ftp://app.example.com", []string{"ftp://app.example.com"}, "", false, false},
		{"loopback alias v4", "http://localhost:8080", []string{"http://127.0.0.1:8080"}, "", true, true},
		{"loopback alias v6", "http://127.0.0.1:8080", []string{"http://[::1]:8080"}, "", true, true},
		{"loopback alias off", "http://localhost:8080", []string{"http://127.0.0.1:8080"}, "", false, false},
		{"loopback other port", "http://localhost:8080", []string{"http://127.0.0.1:9090"}, "", true, false},
		{"loopback other scheme", "http://localhost:8080", []string{"https://127.0.0.1:8080"}, "", true, false},
		{"loopback vs public", "https://app.example.com", []string{"https://localhost"}, "", true, false},
		{"loopback range", "http://localhost", []string{"http://127.1.2.3"}, "", true, true},
		{"not loopback", "http://localhost", []string{"http://10.0.0.1"}, "", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
			for _, o := range c.origin {
				r.Header.Add("Origin", o)
			}
			if c.site != "" {
				r.Header.Set("Sec-Fetch-Site", c.site)
			}
			if got := session.SameOrigin(r, c.public, c.loopback); got != c.want {
				t.Errorf("SameOrigin = %v, want %v", got, c.want)
			}
		})
	}
}

// echo is a handler that reports the session it sees.
func echo(w http.ResponseWriter, r *http.Request) {
	if s, ok := session.FromContext(r.Context()); ok {
		_, _ = io.WriteString(w, "user="+s.UserID)
		return
	}
	_, _ = io.WriteString(w, "anonymous")
}

func TestMiddleware(t *testing.T) {
	t.Parallel()
	const origin = "https://app.example.com"
	cookie := session.Cookie{Name: "acme_session", Secure: true}
	e := newEnv(t)
	tok, s := e.create(t, session.CreateInput{})
	csrf := e.m.CSRFToken(s)
	revoked, _ := e.create(t, session.CreateInput{})
	if err := e.m.Revoke(t.Context(), revoked, ""); err != nil {
		t.Fatal(err)
	}
	h := e.m.Middleware(session.MiddlewareConfig{Cookie: cookie, Origin: origin})(http.HandlerFunc(echo))

	cases := []struct {
		name    string
		method  string
		token   string
		origin  string
		site    string
		csrf    string
		code    int
		body    string
		cleared bool
	}{
		{"anonymous get", http.MethodGet, "", "", "", "", 200, "anonymous", false},
		{"session get", http.MethodGet, tok, "", "", "", 200, "user=alice", false},
		{"session get cross-site", http.MethodGet, tok, "https://evil.example", "cross-site", "", 200, "user=alice", false},
		{"head", http.MethodHead, tok, "", "", "", 200, "user=alice", false},
		{"invalid cookie", http.MethodGet, "garbage", "", "", "", 200, "anonymous", true},
		{"revoked cookie", http.MethodGet, revoked, "", "", "", 200, "anonymous", true},
		{"post with origin and csrf", http.MethodPost, tok, origin, "", csrf, 200, "user=alice", false},
		{"post with fetch site and csrf", http.MethodPost, tok, "", "same-origin", csrf, 200, "user=alice", false},
		{"delete with csrf", http.MethodDelete, tok, origin, "", csrf, 200, "user=alice", false},
		{"post without csrf", http.MethodPost, tok, origin, "", "", 403, "Forbidden\n", false},
		{"post with wrong csrf", http.MethodPost, tok, origin, "", strings.Repeat("A", 43), 403, "Forbidden\n", false},
		{"post without origin", http.MethodPost, tok, "", "", csrf, 403, "Forbidden\n", false},
		{"post cross-origin", http.MethodPost, tok, "https://evil.example", "", csrf, 403, "Forbidden\n", false},
		{"anonymous post same-origin", http.MethodPost, "", origin, "", "", 200, "anonymous", false},
		{"anonymous post cross-origin", http.MethodPost, "", "https://evil.example", "", "", 403, "Forbidden\n", false},
		{"anonymous post no headers", http.MethodPost, "", "", "", "", 403, "Forbidden\n", false},
		{"invalid cookie post", http.MethodPost, "garbage", origin, "", "", 200, "anonymous", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), c.method, origin+"/x", nil)
			if c.token != "" {
				r.AddCookie(cookie.New(c.token))
			}
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
			if c.site != "" {
				r.Header.Set("Sec-Fetch-Site", c.site)
			}
			if c.csrf != "" {
				r.Header.Set(session.DefaultCSRFHeader, c.csrf)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.code || w.Body.String() != c.body {
				t.Errorf("got %d %q, want %d %q", w.Code, w.Body.String(), c.code, c.body)
			}
			setCookie := w.Header().Get("Set-Cookie")
			cleared := strings.HasPrefix(setCookie, "__Host-acme_session=;") && strings.Contains(setCookie, "Max-Age=0")
			if cleared != c.cleared {
				t.Errorf("Set-Cookie %q: cleared %v, want %v", setCookie, cleared, c.cleared)
			}
		})
	}
}

func TestMiddlewareBadCSRFDoesNotTouch(t *testing.T) {
	t.Parallel()
	const origin = "https://app.example.com"
	e := newEnv(t)
	tok, _ := e.create(t, session.CreateInput{})
	h := e.m.Middleware(session.MiddlewareConfig{Cookie: session.Cookie{Name: "acme_session", Secure: true}, Origin: origin})(http.HandlerFunc(echo))
	e.clock.Advance(10 * time.Minute)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	req.Header.Set("Origin", origin)
	req.Header.Set("Cookie", "__Host-acme_session="+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("status %d, want 403", rec.Code)
	}
	got, err := e.m.List(t.Context(), "alice")
	if err != nil || len(got) != 1 {
		t.Fatalf("List = %v, %v", got, err)
	}
	if !got[0].LastSeenAt.Equal(t0) {
		t.Errorf("LastSeenAt = %v after a refused request, want %v", got[0].LastSeenAt, t0)
	}
}

func TestMiddlewareOptions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, s := e.create(t, session.CreateInput{})
	var gotErr error
	h := e.m.Middleware(session.MiddlewareConfig{
		Origin:        "http://localhost:8080",
		LoopbackAlias: true,
		CSRFHeader:    "X-Acme-CSRF",
		OnError: func(w http.ResponseWriter, _ *http.Request, err error) {
			gotErr = err
			w.WriteHeader(http.StatusTeapot)
		},
	})(http.HandlerFunc(echo))
	do := func(csrfHeader string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/x", nil)
		r.AddCookie((session.Cookie{}).New(tok))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set(csrfHeader, e.m.CSRFToken(s))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := do("X-Acme-CSRF"); w.Code != 200 || w.Body.String() != "user=alice" {
		t.Errorf("custom header: %d %q", w.Code, w.Body.String())
	}
	if w := do(session.DefaultCSRFHeader); w.Code != http.StatusTeapot || !errors.Is(gotErr, session.ErrCSRF) {
		t.Errorf("default header with custom config: %d, %v", w.Code, gotErr)
	}
}

func TestMiddlewareStoreError(t *testing.T) {
	t.Parallel()
	st := &failingStore{}
	m, err := session.NewManager(st)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	st.failLookup = true
	h := m.Middleware(session.MiddlewareConfig{Origin: "https://app.example.com"})(http.HandlerFunc(echo))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.AddCookie((session.Cookie{}).New(tok))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError || w.Header().Get("Set-Cookie") != "" {
		t.Errorf("store error: %d, Set-Cookie %q; want 500 and the cookie kept", w.Code, w.Header().Get("Set-Cookie"))
	}
}

func TestMiddlewarePanicsOnBadOrigin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	defer func() {
		if recover() == nil {
			t.Error("Middleware with an invalid origin did not panic")
		}
	}()
	e.m.Middleware(session.MiddlewareConfig{Origin: "app.example.com"})
}

func TestContext(t *testing.T) {
	t.Parallel()
	if _, ok := session.FromContext(t.Context()); ok {
		t.Error("FromContext on an empty context found a session")
	}
	ctx := session.NewContext(t.Context(), session.Session{ID: "x"})
	if s, ok := session.FromContext(ctx); !ok || s.ID != "x" {
		t.Errorf("FromContext = %+v, %v", s, ok)
	}
}
