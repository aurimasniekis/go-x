package webapi_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

var errNotFakeTx = errors.New("not a fakeTx")

// fakeTx is a transaction of [callerSessions] and [callerTokens]: what is
// revoked in it is seen only by reads that go through it. It is never
// committed.
type fakeTx struct {
	session.Querier
	sessions map[string]bool
	tokens   map[string]bool
}

func newFakeTx() *fakeTx { return &fakeTx{sessions: map[string]bool{}, tokens: map[string]bool{}} }

// AfterCommit implements session.TxQuerier.
func (*fakeTx) AfterCommit(func()) {}

type callerSessions struct {
	*session.MemoryStore
	err error // of ByDigestTx
}

func (s *callerSessions) ByDigestTx(ctx context.Context, q session.Querier, digest []byte) (session.Session, []byte, error) {
	if s.err != nil {
		return session.Session{}, nil, s.err
	}
	rec, csrf, err := s.ByDigest(ctx, digest)
	if tx, ok := q.(*fakeTx); ok && tx.sessions[string(digest)] {
		rec.RevokedAt = rec.CreatedAt
	}
	return rec, csrf, err
}

func (s *callerSessions) RevokeTx(_ context.Context, q session.Querier, digest []byte, _ string, _ time.Time) error {
	tx, ok := q.(*fakeTx)
	if !ok {
		return errNotFakeTx
	}
	tx.sessions[string(digest)] = true
	return nil
}

type callerTokens struct {
	*token.MemoryStore[webapi.TokenScope]
	err error // of GetTx
}

func (s *callerTokens) GetTx(ctx context.Context, q token.Querier, id string) (token.Record[webapi.TokenScope], error) {
	if s.err != nil {
		return token.Record[webapi.TokenScope]{}, s.err
	}
	rec, err := s.Get(ctx, id)
	if tx, ok := q.(*fakeTx); ok && tx.tokens[id] {
		rec.RevokedAt = rec.CreatedAt
	}
	return rec, err
}

func (s *callerTokens) RevokeTx(_ context.Context, q token.Querier, id string, _ time.Time) error {
	tx, ok := q.(*fakeTx)
	if !ok {
		return errNotFakeTx
	}
	tx.tokens[id] = true
	return nil
}

// useStores replaces the session and token managers of e with ones over the
// given stores. Call it before the API is built.
func (e *env) useStores(sessions session.Store, tokens token.Store[webapi.TokenScope]) {
	e.t.Helper()
	var err error
	if e.sessions, err = session.NewManager(sessions, session.WithClock(e.now)); err != nil {
		e.t.Fatal(err)
	}
	if e.tokens, err = token.NewManager(token.MustFormat("tapp", "at"), tokens, token.WithClock(e.now)); err != nil {
		e.t.Fatal(err)
	}
}

// seenRequest is what a service route behind an authentication chain saw.
type seenRequest struct {
	principal bool
	check     webapi.CallerCheck
}

type callerEnv struct {
	*env
	mu   sync.Mutex
	last seenRequest
}

// newCallerEnv adds the routes /caller/{browser,bearer,either}, one behind
// each chain and without a guard. They remove the request's credential
// headers before they look for the check.
func newCallerEnv(t *testing.T, mutate func(*env)) *callerEnv {
	t.Helper()
	ce := &callerEnv{}
	ce.env = newEnv(t, func(e *env, _ *[]webapi.Option) {
		if mutate != nil {
			mutate(e)
		}
	})
	record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Cookie")
		r.Header.Del("Authorization")
		var seen seenRequest
		_, seen.principal = webapi.PrincipalFrom(r.Context())
		seen.check, _ = webapi.CallerCheckFrom(r.Context())
		ce.mu.Lock()
		ce.last = seen
		ce.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux := http.NewServeMux()
	mux.Handle("/caller/browser", ce.api.Browser()(record))
	mux.Handle("/caller/bearer", ce.api.Bearer()(record))
	mux.Handle("/caller/either", ce.api.Authenticate()(record))
	mux.Handle("/", ce.srv.Config.Handler)
	ce.srv.Config.Handler = mux
	return ce
}

// visit calls path and returns what the route saw.
func (ce *callerEnv) visit(c *client, path string, opts ...reqOpt) seenRequest {
	ce.t.Helper()
	ce.mu.Lock()
	ce.last = seenRequest{}
	ce.mu.Unlock()
	c.wantStatus(c.do(http.MethodGet, path, nil, opts...), http.StatusNoContent, "")
	ce.mu.Lock()
	defer ce.mu.Unlock()
	return ce.last
}

// signedIn returns a client of a new session of alice and the check of a
// request it made.
func (ce *callerEnv) signedIn() (*client, webapi.CallerCheck) {
	ce.t.Helper()
	c := ce.newClient()
	c.login("alice")
	return c, ce.visit(c, "/caller/browser").check
}

func (ce *callerEnv) issue(in token.IssueInput[webapi.TokenScope]) (string, token.Record[webapi.TokenScope]) {
	ce.t.Helper()
	in.Name = "ci"
	raw, rec, err := ce.tokens.Issue(context.Background(), in)
	if err != nil {
		ce.t.Fatal(err)
	}
	return raw, rec
}

func TestCallerCheckSetWithPrincipal(t *testing.T) {
	t.Parallel()
	ce := newCallerEnv(t, nil)
	alice := ce.addUser("alice", "member")
	bob := ce.addUser("bob", "member")
	secret := []byte("12345678901234567890")
	if err := ce.users.BeginTOTP(context.Background(), bob.ID, secret); err != nil {
		t.Fatal(err)
	}
	if ok, err := ce.users.EnableTOTP(context.Background(), bob.ID, secret, 0, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}

	anon, full, limited := ce.newClient(), ce.newClient(), ce.newClient()
	full.login("alice")
	limited.wantStatus(limited.post("/auth/login", map[string]any{"username": "bob", "password": goodPassword}), http.StatusOK, "")
	raw, _ := ce.issue(token.IssueInput[webapi.TokenScope]{OwnerID: alice.ID})

	for _, tc := range []struct {
		name, path string
		client     *client
		opts       []reqOpt
		want       bool
	}{
		{name: "browser without a session", path: "/caller/browser", client: anon},
		{name: "bearer without a token", path: "/caller/bearer", client: anon},
		{name: "either without a credential", path: "/caller/either", client: anon},
		{name: "browser session", path: "/caller/browser", client: full, want: true},
		{name: "either with a session", path: "/caller/either", client: full, want: true},
		{name: "browser limited session", path: "/caller/browser", client: limited, want: true},
		{name: "either limited session", path: "/caller/either", client: limited, want: true},
		{name: "bearer token", path: "/caller/bearer", client: anon, opts: []reqOpt{bearer(raw)}, want: true},
		{name: "either with a token", path: "/caller/either", client: anon, opts: []reqOpt{bearer(raw)}, want: true},
		{name: "bearer ignores the cookie", path: "/caller/bearer", client: full},
	} {
		// Not parallel: the route records one request at a time.
		seen := ce.visit(tc.client, tc.path, tc.opts...)
		if seen.principal != tc.want || (seen.check != nil) != tc.want {
			t.Errorf("%s: principal %t, check %t, want both %t", tc.name, seen.principal, seen.check != nil, tc.want)
			continue
		}
		if seen.check != nil {
			if err := seen.check(context.Background(), newFakeTx()); err != nil {
				t.Errorf("%s: check = %v", tc.name, err)
			}
		}
	}
}

func TestCallerCheckSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, ce *callerEnv, c *client, userID string)
	}{
		{"sign-out", func(_ *testing.T, _ *callerEnv, c *client, _ string) {
			c.wantStatus(c.post("/auth/logout", nil), http.StatusNoContent, "")
		}},
		{"revoke user", func(t *testing.T, ce *callerEnv, _ *client, userID string) {
			t.Helper()
			if _, err := ce.sessions.RevokeUser(context.Background(), userID, "", "admin"); err != nil {
				t.Fatal(err)
			}
		}},
		{"rotation", func(_ *testing.T, _ *callerEnv, c *client, _ string) {
			c.wantStatus(c.post("/auth/reauth", map[string]any{"password": goodPassword}), http.StatusOK, "")
		}},
		{"idle timeout", func(_ *testing.T, ce *callerEnv, _ *client, _ string) { ce.advance(31 * time.Minute) }},
		{"expiry", func(_ *testing.T, ce *callerEnv, _ *client, _ string) { ce.advance(10000 * time.Hour) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ce := newCallerEnv(t, nil)
			u := ce.addUser("alice", "member")
			c, check := ce.signedIn()
			if err := check(t.Context(), newFakeTx()); err != nil {
				t.Fatalf("before: %v", err)
			}
			tc.end(t, ce, c, u.ID)
			if err := check(t.Context(), newFakeTx()); !errors.Is(err, webapi.ErrSessionEnded) {
				t.Errorf("after = %v, want ErrSessionEnded", err)
			}
		})
	}
}

func TestCallerCheckToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, ce *callerEnv, rec, parent token.Record[webapi.TokenScope])
	}{
		{"revocation", func(t *testing.T, ce *callerEnv, rec, _ token.Record[webapi.TokenScope]) {
			t.Helper()
			if err := ce.tokens.Revoke(context.Background(), rec.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"expiry", func(_ *testing.T, ce *callerEnv, _, _ token.Record[webapi.TokenScope]) { ce.advance(2 * time.Hour) }},
		{"revocation of the parent", func(t *testing.T, ce *callerEnv, _, parent token.Record[webapi.TokenScope]) {
			t.Helper()
			if err := ce.tokens.Revoke(context.Background(), parent.ID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ce := newCallerEnv(t, nil)
			u := ce.addUser("alice", "member")
			_, parent := ce.issue(token.IssueInput[webapi.TokenScope]{OwnerID: u.ID})
			raw, rec := ce.issue(token.IssueInput[webapi.TokenScope]{OwnerID: u.ID, ParentID: parent.ID, TTL: time.Hour})
			check := ce.visit(ce.newClient(), "/caller/bearer", bearer(raw)).check
			if err := check(t.Context(), newFakeTx()); err != nil {
				t.Fatalf("before: %v", err)
			}
			tc.end(t, ce, rec, parent)
			if err := check(t.Context(), newFakeTx()); !errors.Is(err, webapi.ErrSessionEnded) {
				t.Errorf("after = %v, want ErrSessionEnded", err)
			}
		})
	}
}

func TestCallerCheckReadsThroughQuerier(t *testing.T) {
	t.Parallel()
	ss := &callerSessions{MemoryStore: session.NewMemoryStore()}
	ts := &callerTokens{MemoryStore: token.NewMemoryStore[webapi.TokenScope]()}
	ce := newCallerEnv(t, func(e *env) { e.useStores(ss, ts) })
	u := ce.addUser("alice", "member")
	c, sessionCheck := ce.signedIn()
	sessionToken := c.cookieValue("session")
	_, parent := ce.issue(token.IssueInput[webapi.TokenScope]{OwnerID: u.ID})
	raw, rec := ce.issue(token.IssueInput[webapi.TokenScope]{OwnerID: u.ID, ParentID: parent.ID})
	tokenCheck := ce.visit(ce.newClient(), "/caller/bearer", bearer(raw)).check

	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		check  webapi.CallerCheck
		revoke func(tx *fakeTx) error
	}{
		{"session", sessionCheck, func(tx *fakeTx) error { return ce.sessions.RevokeTx(ctx, tx, sessionToken, "test") }},
		{"token", tokenCheck, func(tx *fakeTx) error { return ce.tokens.RevokeTx(ctx, tx, rec.ID) }},
		{"parent token", tokenCheck, func(tx *fakeTx) error { return ce.tokens.RevokeTx(ctx, tx, parent.ID) }},
	} {
		tx := newFakeTx()
		if err := tc.revoke(tx); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := tc.check(ctx, tx); !errors.Is(err, webapi.ErrSessionEnded) {
			t.Errorf("%s: in the transaction = %v, want ErrSessionEnded", tc.name, err)
		}
		if err := tc.check(ctx, newFakeTx()); err != nil {
			t.Errorf("%s: in another transaction = %v", tc.name, err)
		}
	}
}

func TestCallerCheckCannotTell(t *testing.T) {
	t.Parallel()
	broken := errors.New("database is gone")
	for _, tc := range []struct {
		name     string
		sessions session.Store
		tokens   token.Store[webapi.TokenScope]
		want     map[string]error
	}{
		{
			name:     "no transaction support",
			sessions: struct{ session.Store }{session.NewMemoryStore()},
			tokens:   struct{ token.Store[webapi.TokenScope] }{token.NewMemoryStore[webapi.TokenScope]()},
			want:     map[string]error{"session": session.ErrTxUnsupported, "token": token.ErrTxUnsupported},
		},
		{
			name:     "failing store",
			sessions: &callerSessions{MemoryStore: session.NewMemoryStore(), err: broken},
			tokens:   &callerTokens{MemoryStore: token.NewMemoryStore[webapi.TokenScope](), err: broken},
			want:     map[string]error{"session": broken, "token": broken},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ce := newCallerEnv(t, func(e *env) { e.useStores(tc.sessions, tc.tokens) })
			u := ce.addUser("alice", "member")
			_, sessionCheck := ce.signedIn()
			raw, _ := ce.issue(token.IssueInput[webapi.TokenScope]{OwnerID: u.ID})
			checks := map[string]webapi.CallerCheck{
				"session": sessionCheck,
				"token":   ce.visit(ce.newClient(), "/caller/bearer", bearer(raw)).check,
			}
			got := map[string]error{}
			for name, check := range checks {
				err := check(t.Context(), newFakeTx())
				if errors.Is(err, webapi.ErrSessionEnded) {
					t.Errorf("%s = %v, must not be ErrSessionEnded", name, err)
				}
				if errors.Is(err, tc.want[name]) {
					got[name] = tc.want[name]
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("errors = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestContextWithCallerCheck(t *testing.T) {
	t.Parallel()
	if _, ok := webapi.CallerCheckFrom(t.Context()); ok {
		t.Error("a bare context has a check")
	}
	want := errors.New("refused")
	ctx := webapi.ContextWithCallerCheck(t.Context(), func(context.Context, session.Querier) error { return want })
	check, ok := webapi.CallerCheckFrom(ctx)
	if !ok {
		t.Fatal("no check")
	}
	if err := check(ctx, newFakeTx()); !errors.Is(err, want) {
		t.Errorf("check = %v", err)
	}
	if _, ok := webapi.CallerCheckFrom(webapi.ContextWithCallerCheck(ctx, nil)); ok {
		t.Error("a nil check did not remove the one of the context")
	}
}
