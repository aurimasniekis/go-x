package session_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

// bearerReq runs one request through the bearer middleware of m and
// returns the response and the session the handler saw.
func bearerReq(t *testing.T, m *session.Manager, cfg session.BearerConfig, header string) (*httptest.ResponseRecorder, session.Session, bool) {
	t.Helper()
	var got session.Session
	var seen bool
	h := m.BearerMiddleware(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, seen = session.FromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api", nil) // unsafe on purpose: no Origin or CSRF needed
	if header != "" {
		r.Header.Set("Authorization", header)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec, got, seen
}

func TestBearerMiddleware(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, want := e.create(t, session.CreateInput{})
	const prefix = "acme_s_"
	tests := []struct {
		name       string
		cfg        session.BearerConfig
		header     string
		wantStatus int
		wantSeen   bool
		wantAuth   bool // WWW-Authenticate set
	}{
		{"valid", session.BearerConfig{}, "Bearer " + tok, 204, true, false},
		{"lowercase scheme", session.BearerConfig{}, "bearer " + tok, 204, true, false},
		{"uppercase scheme", session.BearerConfig{}, "BEARER " + tok, 204, true, false},
		{"valid with prefix", session.BearerConfig{Prefix: prefix}, "Bearer " + prefix + tok, 204, true, false},
		{"missing prefix", session.BearerConfig{Prefix: prefix}, "Bearer " + tok, 401, false, true},
		{"no header", session.BearerConfig{}, "", 204, false, false},
		{"basic scheme", session.BearerConfig{}, "Basic dTpw", 204, false, false},
		{"scheme only", session.BearerConfig{}, "Bearer", 401, false, true},
		{"scheme and space only", session.BearerConfig{}, "Bearer ", 401, false, true},
		{"two spaces", session.BearerConfig{}, "Bearer  " + tok, 204, true, false},
		{"unknown token", session.BearerConfig{}, "Bearer " + strings.Repeat("A", session.TokenLen), 401, false, true},
		{"malformed token", session.BearerConfig{}, "Bearer not-a-token", 401, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, got, seen := bearerReq(t, e.m, tc.cfg, tc.header)
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if seen != tc.wantSeen {
				t.Errorf("session seen = %v, want %v", seen, tc.wantSeen)
			}
			if seen && got.ID != want.ID {
				t.Errorf("session ID = %q, want %q", got.ID, want.ID)
			}
			if has := rec.Header().Get("WWW-Authenticate") == `Bearer error="invalid_token"`; has != tc.wantAuth {
				t.Errorf("WWW-Authenticate set = %v, want %v", has, tc.wantAuth)
			}
			if strings.Contains(rec.Body.String(), tok) {
				t.Error("response body contains the token")
			}
		})
	}
}

func TestBearerOnErrorAndStoreError(t *testing.T) {
	t.Parallel()
	var got error
	cfg := session.BearerConfig{OnError: func(w http.ResponseWriter, _ *http.Request, err error) {
		got = err
		w.WriteHeader(http.StatusTeapot)
	}}
	e := newEnv(t)
	rec, _, _ := bearerReq(t, e.m, cfg, "Bearer "+strings.Repeat("A", session.TokenLen))
	if rec.Code != http.StatusTeapot || !errors.Is(got, session.ErrUnauthorized) {
		t.Errorf("status %d, err %v", rec.Code, got)
	}

	// A store failure is a server error, not a sign-out.
	m, err := session.NewManager(&failingStore{failLookup: true})
	if err != nil {
		t.Fatal(err)
	}
	rec, _, seen := bearerReq(t, m, session.BearerConfig{}, "Bearer "+strings.Repeat("A", session.TokenLen))
	if rec.Code != http.StatusInternalServerError || seen {
		t.Errorf("status %d, seen %v, want 500, false", rec.Code, seen)
	}
}

// Bearer sessions revoked per link and per signing-key generation: the
// scope revokes by link in the store, WithCheck compares the generation.
func TestBearerScopeAndKeyGeneration(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	keyGen := 1
	revs := session.NewRevocations()
	e := newEnv(t, session.WithRevocations(revs), session.WithCheck(func(_ context.Context, s session.Session) error {
		mu.Lock()
		defer mu.Unlock()
		if s.Data["keygen"] != strconv.Itoa(keyGen) {
			return session.ErrUnauthorized
		}
		return nil
	}))
	mint := func(link string) (string, session.Session) {
		return e.create(t, session.CreateInput{UserID: "tg:" + link, Scope: link, Data: map[string]string{"keygen": "1"}})
	}
	tokA1, _ := mint("link-a")
	tokA2, _ := mint("link-a")
	tokB, _ := mint("link-b")
	status := func(tok string) int {
		rec, _, _ := bearerReq(t, e.m, session.BearerConfig{}, "Bearer "+tok)
		return rec.Code
	}
	for name, tok := range map[string]string{"a1": tokA1, "a2": tokA2, "b": tokB} {
		if got := status(tok); got != http.StatusNoContent {
			t.Fatalf("%s before revocation = %d", name, got)
		}
	}
	au, err := e.m.Authenticate(t.Context(), tokA1)
	if err != nil {
		t.Fatal(err)
	}
	w := e.m.Watch(au)
	defer w.Close()

	if n, err := e.m.RevokeScope(t.Context(), "link-a", "link revoked"); err != nil || n != 2 {
		t.Fatalf("RevokeScope = %d, %v, want 2", n, err)
	}
	if ev := e.audit.last(); ev.Type != session.EventRevokedScope || ev.Scope != "link-a" || ev.Count != 2 {
		t.Errorf("last event = %+v", ev)
	}
	if !signaled(w) {
		t.Error("stream of the revoked link not signaled")
	}
	if got := status(tokA1); got != http.StatusUnauthorized {
		t.Errorf("revoked link session = %d, want 401", got)
	}
	if got := status(tokA2); got != http.StatusUnauthorized {
		t.Errorf("second revoked link session = %d, want 401", got)
	}
	if got := status(tokB); got != http.StatusNoContent {
		t.Errorf("other link's session = %d, want 204", got)
	}

	// A new key generation refuses sessions minted under the old one.
	mu.Lock()
	keyGen = 2
	mu.Unlock()
	if got := status(tokB); got != http.StatusUnauthorized {
		t.Errorf("old key generation = %d, want 401", got)
	}
	if ev := e.audit.last(); ev.Type != session.EventRejected || ev.Reason != session.ReasonCheck {
		t.Errorf("last event = %+v, want rejected/check", ev)
	}
}

func TestWithCheckErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("lookup failed")
	var verdict error
	e := newEnv(t, session.WithCheck(func(context.Context, session.Session) error { return verdict }))
	tok, _ := e.create(t, session.CreateInput{})
	tests := []struct {
		name    string
		verdict error
		check   func(error) bool
	}{
		{"ok", nil, func(err error) bool { return err == nil }},
		{"refused", session.ErrUnauthorized, func(err error) bool { return errors.Is(err, session.ErrUnauthorized) }},
		{"wrapped refusal", fmt.Errorf("x: %w", session.ErrUnauthorized), func(err error) bool { return errors.Is(err, session.ErrUnauthorized) }},
		{"other error", boom, func(err error) bool { return errors.Is(err, boom) && !errors.Is(err, session.ErrUnauthorized) }},
	}
	for _, tc := range tests { // sequential: verdict is shared
		verdict = tc.verdict
		if _, err := e.m.Validate(t.Context(), tok); !tc.check(err) {
			t.Errorf("%s: Validate = %v", tc.name, err)
		}
		if tc.verdict == nil {
			continue
		}
		if _, _, err := e.m.Rotate(t.Context(), tok, session.RotateInput{}); err == nil {
			t.Errorf("%s: Rotate succeeded", tc.name)
		}
	}
}

func TestScopeInheritedAndReplaced(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, s := e.create(t, session.CreateInput{Scope: "a"})
	if s.Scope != "a" {
		t.Fatalf("Scope = %q", s.Scope)
	}
	tok, s, err := e.m.Rotate(t.Context(), tok, session.RotateInput{})
	if err != nil || s.Scope != "a" {
		t.Fatalf("rotate keeps scope: %q, %v", s.Scope, err)
	}
	_, s, err = e.m.Rotate(t.Context(), tok, session.RotateInput{Scope: "b"})
	if err != nil || s.Scope != "b" {
		t.Fatalf("rotate replaces scope: %q, %v", s.Scope, err)
	}
	if _, err := e.m.RevokeScope(t.Context(), "", ""); !errors.Is(err, session.ErrInvalidInput) {
		t.Errorf("RevokeScope(\"\") = %v, want ErrInvalidInput", err)
	}
}
