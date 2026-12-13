package httpmw_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	var nonce string
	h := httpmw.SecurityHeaders(httpmw.SecurityConfig{})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		nonce = httpmw.Nonce(r.Context())
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
	if !regexp.MustCompile(`^[A-Z2-7]{26}$`).MatchString(nonce) {
		t.Fatalf("nonce %q is not 26 base32 characters", nonce)
	}
	want := map[string]string{
		"Content-Security-Policy":      httpmw.DefaultCSP(nonce),
		"X-Content-Type-Options":       "nosniff",
		"X-Frame-Options":              "DENY",
		"Referrer-Policy":              "no-referrer",
		"Cross-Origin-Opener-Policy":   "same-origin",
		"Cross-Origin-Resource-Policy": "same-origin",
		"Permissions-Policy":           httpmw.PermissionsPolicyValue,
		"Strict-Transport-Security":    "",
	}
	for k, v := range want {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if !strings.Contains(want["Content-Security-Policy"], "'nonce-"+nonce+"'") {
		t.Errorf("default CSP lacks the nonce: %s", want["Content-Security-Policy"])
	}
}

func TestSecurityHeadersOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cfg      httpmw.SecurityConfig
		handler  http.HandlerFunc
		wantCSP  func(nonce string) string
		wantHSTS string
		wantXFO  string
	}{
		{
			name:     "HSTS",
			cfg:      httpmw.SecurityConfig{HSTS: true},
			wantCSP:  httpmw.DefaultCSP,
			wantHSTS: httpmw.HSTSValue,
			wantXFO:  "DENY",
		},
		{
			name: "custom CSP per path",
			cfg: httpmw.SecurityConfig{CSP: func(r *http.Request, nonce string) string {
				return "default-src 'none'; script-src 'nonce-" + nonce + "'; x-path " + r.URL.Path
			}},
			wantCSP: func(n string) string { return "default-src 'none'; script-src 'nonce-" + n + "'; x-path /p" },
			wantXFO: "DENY",
		},
		{
			name:    "empty CSP sends none",
			cfg:     httpmw.SecurityConfig{CSP: func(*http.Request, string) string { return "" }},
			wantCSP: func(string) string { return "" },
			wantXFO: "DENY",
		},
		{
			name:    "handler overrides",
			handler: func(w http.ResponseWriter, _ *http.Request) { w.Header().Del("X-Frame-Options") },
			wantCSP: httpmw.DefaultCSP,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var nonce string
			h := httpmw.SecurityHeaders(tt.cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nonce = httpmw.Nonce(r.Context())
				if tt.handler != nil {
					tt.handler(w, r)
				}
			}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, newRequest(t, http.MethodGet, "/p", nil))
			if got, want := w.Header().Get("Content-Security-Policy"), tt.wantCSP(nonce); got != want {
				t.Errorf("CSP = %q, want %q", got, want)
			}
			if got := w.Header().Get("Strict-Transport-Security"); got != tt.wantHSTS {
				t.Errorf("HSTS = %q, want %q", got, tt.wantHSTS)
			}
			if got := w.Header().Get("X-Frame-Options"); got != tt.wantXFO {
				t.Errorf("X-Frame-Options = %q, want %q", got, tt.wantXFO)
			}
		})
	}
}

func TestNonceFresh(t *testing.T) {
	t.Parallel()
	h := httpmw.SecurityHeaders(httpmw.SecurityConfig{})(ok())
	seen := map[string]bool{}
	for range 50 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
		csp := w.Header().Get("Content-Security-Policy")
		if seen[csp] {
			t.Fatal("nonce reused")
		}
		seen[csp] = true
	}
	if got := httpmw.Nonce(t.Context()); got != "" {
		t.Errorf("Nonce outside middleware = %q", got)
	}
}

func TestNoStore(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		prefixes []string
		path     string
		want     string
	}{
		{name: "all responses", path: "/anything", want: "no-store"},
		{name: "matching prefix", prefixes: []string{"/api/", "/login"}, path: "/api/users", want: "no-store"},
		{name: "second prefix", prefixes: []string{"/api/", "/login"}, path: "/login?next=/", want: "no-store"},
		{name: "prefix is literal", prefixes: []string{"/api/"}, path: "/api", want: ""},
		{name: "other path", prefixes: []string{"/api/"}, path: "/static/app.js", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			httpmw.NoStore(tt.prefixes...)(ok()).ServeHTTP(w, newRequest(t, http.MethodGet, tt.path, nil))
			if got := w.Header().Get("Cache-Control"); got != tt.want {
				t.Errorf("Cache-Control = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNoStoreCopiesPrefixes(t *testing.T) {
	t.Parallel()
	prefixes := []string{"/api/"}
	mw := httpmw.NoStore(prefixes...)
	prefixes[0] = "/other/"
	w := httptest.NewRecorder()
	mw(ok()).ServeHTTP(w, newRequest(t, http.MethodGet, "/api/x", nil))
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("NoStore kept a reference to the caller's slice")
	}
}
