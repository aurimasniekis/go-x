package session_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// fixedClock returns a clock for examples that starts at a fixed time
// and can be moved forward.
func fixedClock() (now func() time.Time, advance func(time.Duration)) {
	t := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	return func() time.Time { return t }, func(d time.Duration) { t = t.Add(d) }
}

// The life of a session: created after sign-in, used on later requests,
// and refused once it has been idle for longer than the idle timeout.
func Example() {
	ctx := context.Background()
	now, advance := fixedClock()
	m, err := session.NewManager(session.NewMemoryStore(), session.WithClock(now), session.WithNamespace("acme"))
	if err != nil {
		fmt.Println(err)
		return
	}

	// After the password check succeeded:
	token, s, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password", IP: "192.0.2.7"})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("token length:", len(token))
	fmt.Println("expires:", s.ExpiresAt.Format(time.Kitchen))

	// A later request carries the token in its cookie.
	advance(10 * time.Minute)
	s, err = m.Authenticate(ctx, token)
	fmt.Println("user:", s.UserID, err)

	// Nothing happens for longer than the idle timeout.
	advance(session.DefaultIdle)
	_, err = m.Authenticate(ctx, token)
	fmt.Println(err)
	// Output:
	// token length: 43
	// expires: 9:00PM
	// user: alice <nil>
	// session: unauthorized
}

// Sign-in with a second factor: the password creates a limited
// session, and passing the second factor rotates it into a full one.
func ExampleManager_Rotate() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	token, s, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password", Limited: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("limited:", s.Limited)

	// The TOTP code was right: replace the session.
	newToken, s, err := m.Rotate(ctx, token, session.RotateInput{MFA: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("limited:", s.Limited, "second factor:", !s.MFAAt.IsZero())

	_, err = m.Authenticate(ctx, token)
	fmt.Println("old token:", err)
	_, err = m.Authenticate(ctx, newToken)
	fmt.Println("new token:", err)
	// Output:
	// limited: true
	// limited: false second factor: true
	// old token: session: unauthorized
	// new token: <nil>
}

// Step-up before a sensitive action: the primary authentication must
// be recent, and for some actions the second factor too.
func ExampleManager_RequireRecent() {
	ctx := context.Background()
	now, advance := fixedClock()
	m, err := session.NewManager(session.NewMemoryStore(), session.WithClock(now))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, _, err := m.Create(ctx, session.CreateInput{UserID: "alice", MFA: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	s, _ := m.Authenticate(ctx, token)
	fmt.Println("right after sign-in:", m.RequireRecent(s, true))

	advance(20 * time.Minute)
	s, _ = m.Authenticate(ctx, token)
	err = m.RequireRecent(s, false)
	fmt.Println("20 minutes later:", err, errors.Is(err, session.ErrReauthRequired))

	// The user enters the password again.
	token, s, _ = m.Rotate(ctx, token, session.RotateInput{Reauthenticated: true})
	fmt.Println("after reauthentication:", m.RequireRecent(s, false))
	fmt.Println("with second factor:", m.RequireRecent(s, true))
	_ = token
	// Output:
	// right after sign-in: <nil>
	// 20 minutes later: session: recent authentication required true
	// after reauthentication: <nil>
	// with second factor: session: recent second factor required
}

// The middleware puts the session in the request context and refuses
// unsafe requests without a same-origin proof and a CSRF token.
func ExampleManager_Middleware() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	cookie := session.Cookie{Name: "acme_session", Secure: true}
	mw := m.Middleware(session.MiddlewareConfig{Cookie: cookie, Origin: "https://app.example.com"})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := session.FromContext(r.Context())
		if !ok {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprintln(w, "hello", s.UserID)
	}))

	token, s, err := m.Create(ctx, session.CreateInput{UserID: "alice"})
	if err != nil {
		fmt.Println(err)
		return
	}
	send := func(method, origin, csrf string) {
		r := httptest.NewRequestWithContext(ctx, method, "https://app.example.com/settings", nil)
		r.AddCookie(cookie.New(token))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if csrf != "" {
			r.Header.Set(session.DefaultCSRFHeader, csrf)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		fmt.Printf("%s from %q: %d %s", method, origin, w.Code, w.Body.String())
	}
	send(http.MethodGet, "", "")
	send(http.MethodPost, "https://evil.example", m.CSRFToken(s))
	send(http.MethodPost, "https://app.example.com", "")
	send(http.MethodPost, "https://app.example.com", m.CSRFToken(s))
	// Output:
	// GET from "": 200 hello alice
	// POST from "https://evil.example": 403 Forbidden
	// POST from "https://app.example.com": 403 Forbidden
	// POST from "https://app.example.com": 200 hello alice
}

// Redirect targets from the request are checked before use; refused
// targets come back as "/".
func ExampleSafeRedirect() {
	for _, next := range []string{"/projects/42?tab=runs", "//evil.example", "https://evil.example", "/logout"} {
		target, ok := session.SafeRedirect(next, "/login", "/logout")
		fmt.Printf("%-24q -> %q %v\n", next, target, ok)
	}
	// Output:
	// "/projects/42?tab=runs"  -> "/projects/42?tab=runs" true
	// "//evil.example"         -> "/" false
	// "https://evil.example"   -> "/" false
	// "/logout"                -> "/" false
}

// SameOrigin compares the Origin header with the public origin, and
// falls back to Sec-Fetch-Site.
func ExampleSameOrigin() {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
	r.Header.Set("Origin", "https://app.example.com")
	fmt.Println(session.SameOrigin(r, "https://app.example.com", false))

	r.Header.Set("Origin", "https://evil.example")
	fmt.Println(session.SameOrigin(r, "https://app.example.com", false))

	// A development server reached through another loopback name.
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	fmt.Println(session.SameOrigin(r, "http://localhost:8080", true))
	// Output:
	// true
	// false
	// true
}

// The session cookie gets the "__Host-" prefix when Secure, which keeps
// subdomains from setting it.
func ExampleCookie() {
	c := session.Cookie{Name: "acme_session", Secure: true}
	fmt.Println(c.New("TOKEN").String())
	fmt.Println(c.Clear().String())
	// Output:
	// __Host-acme_session=TOKEN; Path=/; HttpOnly; Secure; SameSite=Lax
	// __Host-acme_session=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Lax
}

// Keyed digests: with an HMAC key, a copy of the session table alone
// cannot confirm a stolen token. Listing the previous key keeps
// sessions created before a key rotation valid until they expire.
func ExampleNewHMAC() {
	current := session.HMACKey{Version: 2, Secret: bytes.Repeat([]byte{2}, 32)}  // load from a secret store
	previous := session.HMACKey{Version: 1, Secret: bytes.Repeat([]byte{1}, 32)} // load from a secret store
	h, err := session.NewHMAC("acme/session/v1", current, previous)
	if err != nil {
		fmt.Println(err)
		return
	}
	m, err := session.NewManager(session.NewMemoryStore(), session.WithHasher(h))
	if err != nil {
		fmt.Println(err)
		return
	}
	_, s, err := m.Create(context.Background(), session.CreateInput{UserID: "alice"})
	fmt.Println(s.UserID, err)
	// Output: alice <nil>
}

// A "where you are signed in" page lists the user's sessions and lets
// them end the others.
func ExampleManager_RevokeUser() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, ua := range []string{"Laptop", "Phone", "Tablet"} {
		if _, _, err := m.Create(ctx, session.CreateInput{UserID: "alice", UserAgent: ua}); err != nil {
			fmt.Println(err)
			return
		}
	}
	list, _ := m.List(ctx, "alice")
	fmt.Println("signed in:", len(list))

	current := list[0] // the session of this request, from session.FromContext
	n, err := m.RevokeUser(ctx, "alice", current.ID, "signed out elsewhere")
	fmt.Println("ended:", n, err)
	list, _ = m.List(ctx, "alice")
	fmt.Println("left:", list[0].UserAgent)
	// Output:
	// signed in: 3
	// ended: 2 <nil>
	// left: Laptop
}
