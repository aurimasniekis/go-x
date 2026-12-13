package session_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

func FuzzSafeRedirect(f *testing.F) {
	for _, s := range []string{
		"/", "/a/b?c=d#e", "//evil.example", "/\\evil", "/%2F%2Fx", "/a/%2e%2e/b", "https://x", "/login/x",
		"/%5c", "/a%0d%0ab", "/.", "/%2e", "/;/x", "/?//evil", "/#//evil",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got, ok := session.SafeRedirect(in, "/login")
		checkRedirect(t, in, got, ok)
		if ok && (got == "/login" || strings.HasPrefix(strings.ToLower(got), "/login/")) {
			t.Fatalf("denied prefix accepted: %q", got)
		}
	})
}

func FuzzSameOrigin(f *testing.F) {
	for _, s := range []string{
		"https://app.example.com", "https://APP.example.com:443", "http://app.example.com", "null", "",
		"https://app.example.com.evil.example", "https://app.example.com@evil.example", "https://[::1]:8443",
		"https://app.example.com#", "https://app.example.com?", "https://app.example.com:", "https://app%2Eexample.com",
	} {
		f.Add(s, "same-origin")
	}
	f.Fuzz(func(t *testing.T, origin, fetchSite string) {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example.com/x", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Header.Set("Sec-Fetch-Site", fetchSite)
		if !session.SameOrigin(r, "https://app.example.com", false) {
			return
		}
		// Anything accepted must name the public origin.
		if origin == "" {
			if fetchSite != "same-origin" {
				t.Fatalf("accepted without Origin and with Sec-Fetch-Site %q", fetchSite)
			}
			return
		}
		lower := strings.ToLower(origin)
		if lower != "https://app.example.com" && lower != "https://app.example.com:443" {
			t.Fatalf("accepted Origin %q", origin)
		}
	})
}

func FuzzAuthenticate(f *testing.F) {
	e := newEnv(f)
	tok, _ := e.create(f, session.CreateInput{})
	f.Add(tok)
	f.Add("")
	f.Add(strings.Repeat("A", session.TokenLen))
	f.Fuzz(func(t *testing.T, in string) {
		s, err := e.m.Validate(t.Context(), in)
		if err == nil && in != tok {
			t.Fatalf("Validate accepted %q as session %s", in, s.ID)
		}
		if err != nil && err != session.ErrUnauthorized { //nolint:errorlint // must be the unwrapped sentinel
			t.Fatalf("Validate(%q) = %v", in, err)
		}
	})
}

func FuzzVerifyCSRF(f *testing.F) {
	e := newEnv(f)
	_, s := e.create(f, session.CreateInput{})
	good := e.m.CSRFToken(s)
	f.Add(good)
	f.Add("")
	f.Fuzz(func(t *testing.T, in string) {
		if e.m.VerifyCSRF(s, in) != (in == good) {
			t.Fatalf("VerifyCSRF(%q) disagrees with equality", in)
		}
	})
}
