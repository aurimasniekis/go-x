package session_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// A reauthentication in one tab must leave the cookie and the CSRF token
// the other tab already holds working.
func TestReauthenticateKeepsOtherTabs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cookie := session.Cookie{Name: "sid"}
	const origin = "http://app.example.com"
	handler := e.m.Middleware(session.MiddlewareConfig{Cookie: cookie, Origin: origin})(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			s, ok := session.FromContext(r.Context())
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/confirm" { // the password was checked
				token, _ := cookie.Value(r)
				if _, err := e.m.Reauthenticate(r.Context(), token, session.ReauthInput{Reauthenticated: true, MFA: true}); err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			if r.URL.Path == "/sensitive" && e.m.RequireRecent(s, true) != nil {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))

	token, created := e.create(t, session.CreateInput{MFA: true})
	s, err := e.m.Authenticate(t.Context(), token)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	csrf := e.m.CSRFToken(s) // rendered into both tabs
	post := func(path string) int {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, origin+path, strings.NewReader(""))
		r.Header.Set("Origin", origin)
		r.Header.Set(session.DefaultCSRFHeader, csrf)
		r.AddCookie(cookie.New(token))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}

	e.clock.Advance(10 * time.Minute)
	if got := post("/sensitive"); got != http.StatusForbidden {
		t.Fatalf("sensitive action before the confirmation = %d, want 403", got)
	}
	if got := post("/confirm"); got != http.StatusNoContent { // first tab
		t.Fatalf("confirm = %d, want 204", got)
	}
	if got := post("/sensitive"); got != http.StatusNoContent { // second tab
		t.Errorf("second tab after the confirmation = %d, want 204", got)
	}
	after, err := e.m.Authenticate(t.Context(), token)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if after.ID != created.ID || e.m.CSRFToken(after) != csrf {
		t.Errorf("ID or CSRF token changed: ID %q, want %q", after.ID, created.ID)
	}
	if !after.ExpiresAt.Equal(created.ExpiresAt) {
		t.Errorf("ExpiresAt = %v, want it unchanged at %v", after.ExpiresAt, created.ExpiresAt)
	}
	if want := t0.Add(10 * time.Minute); !after.AuthAt.Equal(want) || !after.MFAAt.Equal(want) {
		t.Errorf("AuthAt %v, MFAAt %v; want %v", after.AuthAt, after.MFAAt, want)
	}
}

func TestReauthenticate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		limited   bool
		in        session.ReauthInput
		wantErr   error
		auth, mfa bool // which times move
	}{
		{name: "password", in: session.ReauthInput{Reauthenticated: true}, auth: true},
		{name: "second factor", in: session.ReauthInput{MFA: true}, mfa: true},
		{name: "both", in: session.ReauthInput{Reauthenticated: true, MFA: true}, auth: true, mfa: true},
		{name: "nothing", wantErr: session.ErrInvalidInput},
		{name: "limited password", limited: true, in: session.ReauthInput{Reauthenticated: true}, auth: true},
		{name: "limited second factor", limited: true, in: session.ReauthInput{Reauthenticated: true, MFA: true}, wantErr: session.ErrRotateRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			token, before := e.create(t, session.CreateInput{Limited: tt.limited})
			e.clock.Advance(time.Minute)
			got, err := e.m.Reauthenticate(t.Context(), token, tt.in)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Reauthenticate = %v, want %v", err, tt.wantErr)
			}
			stored, verr := e.m.Validate(t.Context(), token)
			if verr != nil {
				t.Fatalf("Validate: %v", verr)
			}
			now := e.clock.Now()
			want := before
			if tt.auth {
				want.AuthAt = now
			}
			if tt.mfa {
				want.MFAAt = now
			}
			if !sameSession(stored, want) {
				t.Errorf("stored = %+v, want %+v", stored, want)
			}
			if err != nil {
				return
			}
			if !sameSession(got, want) || e.m.CSRFToken(got) != e.m.CSRFToken(before) {
				t.Errorf("returned = %+v, want %+v with the same CSRF token", got, want)
			}
			if ev := e.audit.last(); ev.Type != session.EventReauthenticated || ev.SessionID != before.ID || ev.UserID != "alice" {
				t.Errorf("audit = %+v, want reauthenticated", ev)
			}
		})
	}
}

// reauthFails is a memory store whose reauthentication fails.
type reauthFails struct {
	*session.MemoryStore
	err error
}

func (s reauthFails) Reauthenticate(context.Context, []byte, time.Time, time.Time) error {
	return s.err
}

// bareStore hides every optional interface of its store.
type bareStore struct{ session.Store }

// txOnlyStore can write in a transaction but not reauthenticate.
type txOnlyStore struct{ session.TxStore }

func TestReauthenticateErrors(t *testing.T) {
	t.Parallel()
	in := session.ReauthInput{Reauthenticated: true}
	broken := errors.New("broken")
	tests := []struct {
		name    string
		store   func(*session.MemoryStore) session.Store
		token   string // empty: a real one
		wantErr error
		wantTx  error
	}{
		{name: "bad token", store: func(st *session.MemoryStore) session.Store { return st }, token: "nope", wantErr: session.ErrUnauthorized, wantTx: session.ErrUnauthorized},
		{name: "plain store", store: func(st *session.MemoryStore) session.Store { return bareStore{st} }, wantErr: session.ErrReauthUnsupported, wantTx: session.ErrTxUnsupported},
		{name: "tx store", store: func(st *session.MemoryStore) session.Store { return txOnlyStore{st} }, wantErr: session.ErrReauthUnsupported, wantTx: session.ErrReauthUnsupported},
		{name: "revoked meanwhile", store: func(st *session.MemoryStore) session.Store { return reauthFails{st, session.ErrRevoked} }, wantErr: session.ErrUnauthorized},
		{name: "store error", store: func(st *session.MemoryStore) session.Store { return reauthFails{st, broken} }, wantErr: broken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, err := session.NewManager(tt.store(session.NewMemoryStore()))
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			token, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if tt.token != "" {
				token = tt.token
			}
			if _, err := m.Reauthenticate(t.Context(), token, in); !errors.Is(err, tt.wantErr) {
				t.Errorf("Reauthenticate = %v, want %v", err, tt.wantErr)
			}
			if tt.wantTx != nil {
				if _, err := m.ReauthenticateTx(t.Context(), nil, token, in); !errors.Is(err, tt.wantTx) {
					t.Errorf("ReauthenticateTx = %v, want %v", err, tt.wantTx)
				}
			}
		})
	}
}

func TestReauthenticateTxAuditsAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token, _ := e.create(t, session.CreateInput{})
	var commit []func()
	q := session.NewTxQuerier(nil, func(f func()) { commit = append(commit, f) })
	if _, err := e.m.ReauthenticateTx(t.Context(), q, token, session.ReauthInput{MFA: true}); err != nil {
		t.Fatalf("ReauthenticateTx: %v", err)
	}
	if got := e.audit.last().Type; got != session.EventCreated {
		t.Fatalf("audit before commit = %v, want only created", got)
	}
	for _, f := range commit {
		f()
	}
	if got := e.audit.last().Type; got != session.EventReauthenticated {
		t.Errorf("audit after commit = %v, want reauthenticated", got)
	}
}
