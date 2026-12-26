package sqlusers_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

const origin = "http://app.test"

// With the real sign-in API: the principal's roles follow group changes, a
// disabled user is signed out at once, and the Service finds its caller in
// the principal.
func TestWithWebAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	hasher, err := password.New(password.WithParams(password.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 16, SaltLen: 16}))
	must(t, err)
	api, err := webapi.New(webapi.Config{
		PublicURL: origin, Users: e.store, Sessions: e.sessions, RBAC: e.engine, Domain: domain,
		RecoveryKey: []byte("0123456789abcdef0123456789abcdef"), Hasher: hasher,
	})
	must(t, err)
	// The default caller.
	svc, err := sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine),
		sqlusers.WithHasher(hasher))
	must(t, err)

	mux := http.NewServeMux()
	api.Mount(mux)
	var callErr error
	mux.Handle("GET /create-group", api.Browser()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, callErr = svc.CreateGroup(r.Context(), sqlusers.NewGroup{Name: "by " + r.URL.Query().Get("name")})
	})))

	send := func(method, path, body string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	login := func(name string) []*http.Cookie {
		t.Helper()
		rec := send(http.MethodPost, "/auth/login", `{"username":"`+name+`","password":"long enough password"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("login %s: %d %s", name, rec.Code, rec.Body)
		}
		return rec.Result().Cookies()
	}
	me := func(c []*http.Cookie) webapi.Me {
		t.Helper()
		var doc webapi.Me
		must(t, json.Unmarshal(send(http.MethodGet, "/auth/me", "", c).Body.Bytes(), &doc))
		return doc
	}
	create := func(name string) sqlusers.Account {
		t.Helper()
		a, err := svc.Create(ctx, sqlusers.NewAccount{Username: name, Password: "long enough password"})
		must(t, err)
		return a
	}

	admin := create("alice")
	bob := create("bob")
	e.group("admins", adminRole, admin)
	g := e.group("editors", nil, bob)
	must(t, e.engine.Reload(ctx))

	ac, bc := login("ALICE"), login("bob")
	if doc := me(bc); len(doc.Roles) != 0 {
		t.Errorf("roles = %v", doc.Roles)
	}
	current, err := svc.Group(ctx, g.ID)
	must(t, err)
	_, err = svc.UpdateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles("editor")}, current.Version)
	must(t, err)
	if doc := me(bc); !slices.Equal(doc.Roles, *roles("editor")) {
		t.Errorf("roles = %v, want editor", doc.Roles)
	}

	send(http.MethodGet, "/create-group?name=bob", "", bc)
	if !errors.Is(callErr, sqlusers.ErrNotAdmin) {
		t.Errorf("a member: %v", callErr)
	}
	send(http.MethodGet, "/create-group?name=alice", "", ac)
	must(t, callErr)

	// A session still waiting for its second factor is no administrator.
	must(t, e.store.BeginTOTP(ctx, admin.ID, []byte("12345678901234567890")))
	_, err = e.store.EnableTOTP(ctx, admin.ID, []byte("12345678901234567890"), 1, nil)
	must(t, err)
	limited := login("alice")
	if !me(limited).Limited {
		t.Fatal("the session is not limited")
	}
	callErr = nil
	send(http.MethodGet, "/create-group?name=limited", "", limited)
	if !errors.Is(callErr, sqlusers.ErrNotAdmin) {
		t.Errorf("a limited session: %v", callErr)
	}

	got, err := svc.Get(ctx, bob.ID)
	must(t, err)
	_, err = svc.Update(ctx, bob.ID, sqlusers.Change{Disabled: new(true)}, got.Version)
	must(t, err)
	if me(bc).Authenticated {
		t.Error("a disabled user is still signed in")
	}
}
