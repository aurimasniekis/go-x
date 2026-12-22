package session_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// TestMiddlewareRefusedCookie sends a request with a cookie whose session
// is refused and checks whether the response clears it.
func TestMiddlewareRefusedCookie(t *testing.T) {
	t.Parallel()
	rotate := func(t *testing.T, e *env, tok string) {
		t.Helper()
		if _, _, err := e.m.Rotate(t.Context(), tok, session.RotateInput{}); err != nil {
			t.Fatalf("Rotate: %v", err)
		}
	}
	revoke := func(reason string) func(*testing.T, *env, string) {
		return func(t *testing.T, e *env, tok string) {
			t.Helper()
			if err := e.m.Revoke(t.Context(), tok, reason); err != nil {
				t.Fatalf("Revoke: %v", err)
			}
		}
	}
	idle := func(_ *testing.T, e *env, _ string) { e.clock.Advance(time.Hour) }
	cases := []struct {
		name   string
		method string
		keep   bool
		end    func(*testing.T, *env, string)
		clears bool
	}{
		{"rotated", http.MethodGet, false, rotate, false},
		{"rotated, unsafe request", http.MethodPost, false, rotate, false},
		{"rotated by the application", http.MethodGet, false, revoke(session.ReasonRotated), false},
		{"rotated, then expired", http.MethodGet, false, func(t *testing.T, e *env, tok string) {
			t.Helper()
			rotate(t, e, tok)
			e.clock.Advance(24 * time.Hour)
		}, false},
		{"signed out", http.MethodGet, false, revoke(session.ReasonLogout), true},
		{"idle", http.MethodGet, false, idle, true},
		{"idle, kept", http.MethodGet, true, idle, false},
		{"signed out, kept", http.MethodGet, true, revoke(session.ReasonLogout), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const origin = "https://app.example.com"
			e := newEnv(t)
			tok, _ := e.create(t, session.CreateInput{})
			cookie := session.Cookie{Name: "acme_session", Secure: true}
			h := e.m.Middleware(session.MiddlewareConfig{Cookie: cookie, Origin: origin, KeepRefusedCookie: c.keep})(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, ok := session.FromContext(r.Context()); ok {
						t.Error("refused session in the context")
					}
					w.WriteHeader(http.StatusNoContent)
				}))
			c.end(t, e, tok)

			r := httptest.NewRequestWithContext(t.Context(), c.method, "/", nil)
			r.Header.Set("Origin", origin)
			r.AddCookie(cookie.New(tok))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)

			if w.Code != http.StatusNoContent {
				t.Fatalf("status %d, want %d", w.Code, http.StatusNoContent)
			}
			got := w.Header().Values("Set-Cookie")
			if c.clears {
				if len(got) != 1 || got[0] != cookie.Clear().String() {
					t.Errorf("Set-Cookie = %q, want the clearing cookie", got)
				}
			} else if len(got) != 0 {
				t.Errorf("Set-Cookie = %q, want none", got)
			}
		})
	}
}
