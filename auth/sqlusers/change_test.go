package sqlusers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

const (
	apiOrigin   = "https://app.test" // identity providers want https
	apiPassword = "long enough password"
	apiReset    = "a password set by an operator"
)

// watched is a Store that sees the writes auth/webapi asks for: before runs
// ahead of the write, and given collects what the write passes to the check.
type watched struct {
	*sqlusers.Store
	before func()
	given  []session.Querier
	// signingUp runs ahead of CreateFederated.
	signingUp func(context.Context)
}

func (w *watched) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	if w.signingUp != nil {
		w.signingUp(ctx)
	}
	return w.Store.CreateFederated(ctx, c)
}

func (w *watched) watch(ctx context.Context) context.Context {
	if w.before != nil {
		w.before()
	}
	check, ok := webapi.ChangeCheckFrom(ctx)
	if !ok {
		return ctx
	}
	return webapi.ContextWithChangeCheck(ctx, func(ctx context.Context, q session.Querier, now webapi.User) error {
		w.given = append(w.given, q)
		return check(ctx, q, now)
	})
}

func (w *watched) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	return w.Store.ReplacePasswordHash(w.watch(ctx), id, old, fresh)
}

func (w *watched) BeginTOTP(ctx context.Context, id string, secret []byte) error {
	return w.Store.BeginTOTP(w.watch(ctx), id, secret)
}

func (w *watched) EnableTOTP(ctx context.Context, id string, secret []byte, step int64, recovery [][]byte) (bool, error) {
	return w.Store.EnableTOTP(w.watch(ctx), id, secret, step, recovery)
}

func (w *watched) DisableTOTP(ctx context.Context, id string) error {
	return w.Store.DisableTOTP(w.watch(ctx), id)
}

func (w *watched) ReplaceRecoveryCodes(ctx context.Context, id string, digests [][]byte) error {
	return w.Store.ReplaceRecoveryCodes(w.watch(ctx), id, digests)
}

func (w *watched) LinkIdentity(ctx context.Context, id, issuer, subject string) error {
	return w.Store.LinkIdentity(w.watch(ctx), id, issuer, subject)
}

func (w *watched) UnlinkIdentity(ctx context.Context, id, issuer, subject string) error {
	return w.Store.UnlinkIdentity(w.watch(ctx), id, issuer, subject)
}

// apiSetup says how an [apiEnv] differs from the usual one.
type apiSetup struct {
	users []sqlusers.Option
	// sessionTables names the tables of the sessions.
	sessionTables []sqlstore.Option
	// elsewhere keeps the sessions in a database of their own, without their
	// tables next to the accounts.
	elsewhere bool
	// api are further options of the sign-in API.
	api []webapi.Option
	// db are further options of the database of the accounts.
	db []sqlitetest.Option
}

// apiEnv is the sign-in API on the Store, with a real session manager and an
// identity provider, and one browser.
type apiEnv struct {
	t        *testing.T
	db       *sqlitedb.DB
	store    *watched
	svc      *sqlusers.Service
	sessions *session.Manager
	hasher   *password.Hasher
	idp      *oidctest.IDP
	mux      *http.ServeMux
	now      time.Time
	// recorded holds the transaction of every WithRecord call.
	recorded []*sqlitedb.Tx
	cookies  map[string]*http.Cookie
	csrf     string
	userID   string
}

func newAPIEnv(t *testing.T, setup apiSetup) *apiEnv {
	t.Helper()
	a := &apiEnv{t: t, db: openDB(t, setup.db...), idp: oidctest.New(t), now: time.Now(), cookies: map[string]*http.Cookie{}}
	clock := func() time.Time { return a.now }
	sessionDB := a.db
	if setup.elsewhere {
		sessionDB = openDB(t)
	}
	must(t, sqlstore.Install(t.Context(), sessionDB, setup.sessionTables...))
	must(t, sqlusers.Install(t.Context(), a.db, setup.users...))
	opts := append(storeOptions(), sqlusers.WithRecord(
		func(_ context.Context, tx *sqlitedb.Tx, _ sqlusers.Recorded) error {
			a.recorded = append(a.recorded, tx)
			return nil
		}))
	a.store = &watched{Store: sqlusers.New(a.db, append(opts, setup.users...)...)}

	must(t, a.db.Tx(t.Context(), "app", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(t.Context(), "CREATE TABLE app_log (event TEXT NOT NULL)")
		return err
	}))
	var err error
	// The hook writes next to the accounts: called inside the transaction of
	// an account change, it would wait for that transaction.
	a.sessions, err = session.NewManager(sqlstore.Sessions(sessionDB, setup.sessionTables...),
		session.WithIDFunc(sqlstore.NewSessionID), session.WithClock(clock),
		session.WithAudit(func(ctx context.Context, ev session.Event) {
			ctx = context.WithoutCancel(ctx)
			if err := a.db.Tx(ctx, "audit", func(tx *sqlitedb.Tx) error {
				_, err := tx.ExecContext(ctx, "INSERT INTO app_log (event) VALUES (?)", sprint(ev.Type))
				return err
			}); err != nil {
				t.Errorf("session audit hook: %v", err)
			}
		}))
	must(t, err)
	a.hasher, err = password.New(password.WithParams(password.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 16, SaltLen: 16}))
	must(t, err)
	engine, err := rbac.New(t.Context(), rbacPolicy(), a.store)
	must(t, err)
	client := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithNetPolicy(a.idp.NetPolicy()))
	api, err := webapi.New(webapi.Config{
		PublicURL: apiOrigin, Users: a.store, Sessions: a.sessions, RBAC: engine, Domain: domain,
		RecoveryKey: []byte("0123456789abcdef0123456789abcdef"), Hasher: a.hasher,
	}, append([]webapi.Option{
		webapi.WithClock(clock),
		webapi.WithOIDC(client, webapi.SSOProvider{Provider: a.idp.Provider("idp"), Label: "SSO"}),
	}, setup.api...)...)
	must(t, err)
	a.mux = http.NewServeMux()
	api.Mount(a.mux)
	a.svc, err = sqlusers.NewService(a.store.Store, policy(), sqlusers.WithSessions(a.sessions),
		sqlusers.WithRBAC(engine), sqlusers.WithHasher(a.hasher))
	must(t, err)
	return a
}

// signUp creates the account "bob", next to an administrator, and signs it in.
func (a *apiEnv) signUp() {
	a.t.Helper()
	_, err := a.svc.CreateFirst(a.t.Context(), sqlusers.NewAccount{Username: "alice", Password: apiPassword})
	must(a.t, err)
	bob, err := a.svc.Create(a.t.Context(), sqlusers.NewAccount{Username: "bob", Password: apiPassword})
	must(a.t, err)
	a.userID = bob.ID
	a.login()
}

func (a *apiEnv) login() {
	a.t.Helper()
	a.ok(a.do(http.MethodPost, "/auth/login", map[string]string{"username": "bob", "password": apiPassword}))
}

func (a *apiEnv) do(method, path string, body any) *httptest.ResponseRecorder {
	a.t.Helper()
	var content strings.Builder
	if body != nil {
		must(a.t, json.NewEncoder(&content).Encode(body))
	}
	req := httptest.NewRequestWithContext(a.t.Context(), method, apiOrigin+path, strings.NewReader(content.String()))
	req.Header.Set("Origin", apiOrigin)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.csrf != "" {
		req.Header.Set("X-CSRF-Token", a.csrf)
	}
	for _, c := range a.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(a.cookies, c.Name)
			continue
		}
		a.cookies[c.Name] = c
	}
	var doc struct {
		CSRF string    `json:"csrf_token"`
		Me   webapi.Me `json:"me"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &doc) // redirects have no document
	switch {
	case doc.CSRF != "":
		a.csrf = doc.CSRF
	case doc.Me.CSRFToken != "":
		a.csrf = doc.Me.CSRFToken
	}
	return rec
}

func (a *apiEnv) ok(rec *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	a.t.Helper()
	if rec.Code >= http.StatusBadRequest || strings.Contains(rec.Header().Get("Location"), "sso_error") {
		a.t.Fatalf("status %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	return rec
}

// enroll starts two-factor enrollment and returns the request that confirms
// it.
func (a *apiEnv) enroll() (confirm map[string]string) {
	a.t.Helper()
	var doc webapi.Enrollment
	must(a.t, json.Unmarshal(a.ok(a.do(http.MethodPost, "/auth/2fa/enroll", nil)).Body.Bytes(), &doc))
	secret, err := otp.DecodeSecret(doc.Secret)
	must(a.t, err)
	var totp otp.TOTP
	return map[string]string{"code": totp.Code(secret, totp.Step(a.now))}
}

func (a *apiEnv) enableTOTP() {
	a.t.Helper()
	a.ok(a.do(http.MethodPost, "/auth/2fa/confirm", a.enroll()))
}

// apiChange is one account change a signed-in user asks for.
type apiChange struct {
	name string
	// prepare brings the account to where the change applies, with two-factor
	// authentication on or pending, and returns the request that writes.
	prepare func(a *apiEnv) func() *httptest.ResponseRecorder
}

func apiChanges() []apiChange {
	request := func(a *apiEnv, method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return a.do(method, path, body) }
	}
	return []apiChange{
		{"password", func(a *apiEnv) func() *httptest.ResponseRecorder {
			a.enableTOTP()
			return request(a, http.MethodPost, "/auth/password",
				map[string]string{"current_password": apiPassword, "new_password": "chosen by the user"})
		}},
		{"begin two-factor", func(a *apiEnv) func() *httptest.ResponseRecorder {
			a.enroll()
			return request(a, http.MethodPost, "/auth/2fa/enroll", nil)
		}},
		{"enable two-factor", func(a *apiEnv) func() *httptest.ResponseRecorder {
			return request(a, http.MethodPost, "/auth/2fa/confirm", a.enroll())
		}},
		{"disable two-factor", func(a *apiEnv) func() *httptest.ResponseRecorder {
			a.enableTOTP()
			return request(a, http.MethodPost, "/auth/2fa/disable", nil)
		}},
		{"recovery codes", func(a *apiEnv) func() *httptest.ResponseRecorder {
			a.enableTOTP()
			return request(a, http.MethodPost, "/auth/2fa/recovery-codes", nil)
		}},
		{"link identity", func(a *apiEnv) func() *httptest.ResponseRecorder {
			a.enableTOTP()
			var start webapi.LinkStart
			must(a.t, json.Unmarshal(a.ok(a.do(http.MethodPost, "/auth/sso/idp/link", nil)).Body.Bytes(), &start))
			back := a.idp.Authorize(a.t.Context(), start.URL)
			return request(a, http.MethodGet, back.RequestURI(), nil)
		}},
		{"unlink identity", func(a *apiEnv) func() *httptest.ResponseRecorder {
			a.enableTOTP()
			must(a.t, a.store.Store.LinkIdentity(a.t.Context(), a.userID, a.idp.Issuer(), "bob"))
			var list webapi.IdentityList
			must(a.t, json.Unmarshal(a.ok(a.do(http.MethodGet, "/auth/identities", nil)).Body.Bytes(), &list))
			return request(a, http.MethodDelete, "/auth/identities/"+list.Identities[0].ID, nil)
		}},
	}
}

// operatorChanges are changes of the Service that end the user's sessions.
func operatorChanges() map[string]func(a *apiEnv) error {
	update := func(c sqlusers.Change) func(*apiEnv) error {
		return func(a *apiEnv) error {
			got, err := a.svc.Get(a.t.Context(), a.userID)
			if err != nil {
				return err
			}
			return errOnly(a.svc.Update(a.t.Context(), a.userID, c, got.Version))
		}
	}
	return map[string]func(a *apiEnv) error{
		"two-factor reset": func(a *apiEnv) error { return errOnly(a.svc.ResetTwoFactor(a.t.Context(), a.userID)) },
		"new password":     update(sqlusers.Change{Password: new(apiReset)}),
		"disable":          update(sqlusers.Change{Disabled: new(true)}),
		"delete": func(a *apiEnv) error {
			got, err := a.svc.Get(a.t.Context(), a.userID)
			if err != nil {
				return err
			}
			return a.svc.Delete(a.t.Context(), a.userID, got.Version)
		},
	}
}

// The check of auth/webapi, and so the session manager, reads through the
// transaction that writes: the one WithRecord gets.
func checkTransaction(t *testing.T, setup apiSetup, c apiChange) {
	t.Helper()
	a := newAPIEnv(t, setup)
	a.signUp()
	send := c.prepare(a)
	a.store.given, a.recorded = nil, nil
	a.ok(send())
	if len(a.store.given) != 1 || len(a.recorded) != 1 {
		t.Fatalf("checks = %d, records = %d, want one of each", len(a.store.given), len(a.recorded))
	}
	if tx, ok := a.store.given[0].(*sqlitedb.Tx); !ok || tx != a.recorded[0] {
		t.Errorf("the check got %T %p, want the transaction of the write %p", a.store.given[0], a.store.given[0], a.recorded[0])
	}
}

func TestAccountChangeChecksInItsTransaction(t *testing.T) {
	t.Parallel()
	for _, c := range apiChanges() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			checkTransaction(t, apiSetup{}, c)
		})
	}
}

// refusedAfter makes the change while the operator's change commits between the
// checks of auth/webapi and the write.
func refusedAfter(t *testing.T, setup apiSetup, c apiChange, operator func(*apiEnv) error, state func(*apiEnv) string) {
	t.Helper()
	a := newAPIEnv(t, setup)
	a.signUp()
	send := c.prepare(a)

	var before string
	var records int
	a.store.before = func() {
		a.store.before = nil
		if err := operator(a); err != nil {
			t.Errorf("operator: %v", err)
		}
		before, records = state(a), len(a.recorded)
	}
	rec := send()
	if a.store.before != nil {
		t.Fatalf("no write was asked for: %d %s", rec.Code, rec.Body)
	}
	if location := rec.Header().Get("Location"); location != "" {
		if !strings.Contains(location, "sso_error=failed") {
			t.Errorf("redirect to %q", location)
		}
	} else if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "unauthenticated") {
		t.Errorf("status %d %s, want 401", rec.Code, rec.Body)
	}
	if after := state(a); after != before {
		t.Errorf("a refused change changed the database:\n%s\nwas\n%s", after, before)
	}
	if len(a.recorded) != records {
		t.Errorf("a refused change was recorded")
	}
}

func TestAccountChangeRefusedAfterAnOperatorChange(t *testing.T) {
	t.Parallel()
	dump := func(a *apiEnv) string { return (&env{tb: a.t, db: a.db}).dump() }
	for name, operator := range operatorChanges() {
		for _, c := range apiChanges() {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				refusedAfter(t, apiSetup{}, c, operator, dump)
			})
		}
	}
}

func TestAccountChangeWithCustomTables(t *testing.T) {
	t.Parallel()
	setup := apiSetup{
		users:         []sqlusers.Option{sqlusers.WithTables(customTables())},
		sessionTables: []sqlstore.Option{sqlstore.WithTables(sqlstore.Tables{Sessions: "app_sessions"})},
	}
	reset := operatorChanges()["two-factor reset"]
	// The account is what a refused change could have written.
	account := func(a *apiEnv) string {
		got, err := a.svc.Get(a.t.Context(), a.userID)
		must(a.t, err)
		identities, err := a.store.Identities(a.t.Context(), a.userID)
		must(a.t, err)
		return sprint(got) + sprint(identities)
	}
	for _, c := range apiChanges() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			checkTransaction(t, setup, c)
			refusedAfter(t, setup, c, reset, account)
		})
	}
}

// A Store whose sessions are in another database cannot confirm a change, so
// it stores none.
func TestAccountChangeWithSessionsElsewhere(t *testing.T) {
	t.Parallel()
	a := newAPIEnv(t, apiSetup{elsewhere: true})
	hash, err := a.hasher.Hash(t.Context(), apiPassword)
	must(t, err)
	seeder{a.store.Store, t, a.db}.Add(webapi.User{ID: "u1", Username: "bob", PasswordHash: hash})
	a.login()

	rec := a.do(http.MethodPost, "/auth/password",
		map[string]string{"current_password": apiPassword, "new_password": "chosen by the user"})
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d %s, want 500", rec.Code, rec.Body)
	}
	got, err := a.store.UserByID(t.Context(), "u1")
	must(t, err)
	if got.PasswordHash != hash {
		t.Error("a password was stored")
	}
}
