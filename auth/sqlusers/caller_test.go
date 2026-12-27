package sqlusers_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// The credential of the request that a test calls the Service from.
const (
	bySession = "session"
	byToken   = "token"
)

// callerEnv is an env whose Service finds the caller as it does by default,
// behind a real webapi.API, with an administrator who asks.
type callerEnv struct {
	*env

	rec    *recorder
	api    *webapi.API
	tokens *token.Manager[webapi.TokenScope]
	admin  sqlusers.Account
}

func newCallerEnv(t *testing.T) *callerEnv {
	t.Helper()
	e, r := newRecordEnv(t)
	c := &callerEnv{env: e, rec: r}
	var err error
	e.svc, err = sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions),
		sqlusers.WithTokens(e.tokens), sqlusers.WithRBAC(reloader{e}), sqlusers.WithHasher(plainHasher{}))
	must(t, err)
	c.tokens, err = token.NewManager(token.MustFormat("acme", "at"), sqlstore.Tokens[webapi.TokenScope](e.db),
		token.WithIDFunc(sqlstore.NewTokenID))
	must(t, err)
	hasher, err := password.New(password.WithParams(password.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 16, SaltLen: 16}))
	must(t, err)
	c.api, err = webapi.New(webapi.Config{
		PublicURL: apiOrigin, Users: e.store, Sessions: e.sessions, Tokens: c.tokens, RBAC: e.engine,
		Domain: domain, Hasher: hasher, RecoveryKey: []byte("0123456789abcdef0123456789abcdef"),
	})
	must(t, err)
	return c
}

// request serves one request that the administrator authenticates with by, and
// runs handle with its context. end ends that session or token.
func (c *callerEnv) request(by string, handle func(ctx context.Context, end func())) {
	t := c.tb
	t.Helper()
	ctx := t.Context()
	if c.admin.ID == "" {
		c.admin = c.user("operator", "admin")
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, apiOrigin+"/admin", strings.NewReader(""))
	var end func()
	switch by {
	case bySession:
		raw, _, err := c.sessions.Create(ctx, session.CreateInput{UserID: c.admin.ID, Method: "password"})
		must(t, err)
		req.AddCookie(&http.Cookie{
			Name: session.HostPrefix + "session", Value: raw, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		})
		end = func() {
			_, err := c.sessions.RevokeUser(ctx, c.admin.ID, "", "signed_out")
			must(t, err)
		}
	case byToken:
		secret, record, err := c.tokens.Issue(ctx, token.IssueInput[webapi.TokenScope]{
			Name: "ci", OwnerID: c.admin.ID,
			Scope: webapi.TokenScope{Permissions: []rbac.Permission{{Object: "admin", Action: "use"}}},
		})
		must(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)
		end = func() { must(t, c.tokens.Revoke(ctx, record.ID)) }
	}
	served := false
	rec := httptest.NewRecorder()
	c.api.Authenticate()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if p, ok := webapi.PrincipalFrom(r.Context()); ok && p.UserID == c.admin.ID {
			served = true
			handle(r.Context(), end)
		}
	})).ServeHTTP(rec, req)
	if !served {
		t.Fatalf("not authenticated by %s: %d %s", by, rec.Code, rec.Body)
	}
}

// callerCases are the writes of the Service: the cases of writeCases, with the
// calls that change nothing, and calls on objects that do not exist.
func callerCases() []writeCase {
	var cases []writeCase
	for _, c := range writeCases() {
		if strings.HasPrefix(c.method, "Service.") && c.method != "Service.CreateFirst" {
			cases = append(cases, c)
		}
	}
	unknown := func(method string, call func(*env, context.Context) error) writeCase {
		return writeCase{method: method, name: "unknown target", prepare: func(e *env) func(context.Context) error {
			return func(ctx context.Context) error { return call(e, ctx) }
		}}
	}
	return append(cases,
		unknown("Service.Update", func(e *env, ctx context.Context) error {
			return errOnly(e.svc.Update(ctx, "usr_none", sqlusers.Change{DisplayName: new("x")}, 1))
		}),
		unknown("Service.Delete", func(e *env, ctx context.Context) error { return e.svc.Delete(ctx, "usr_none", 1) }),
		unknown("Service.ResetTwoFactor", func(e *env, ctx context.Context) error {
			return errOnly(e.svc.ResetTwoFactor(ctx, "usr_none"))
		}),
		unknown("Service.UpdateGroup", func(e *env, ctx context.Context) error {
			return errOnly(e.svc.UpdateGroup(ctx, "grp_none", sqlusers.GroupChange{}, 1))
		}),
		unknown("Service.ChangeMembers", func(e *env, ctx context.Context) error {
			return errOnly(e.svc.ChangeMembers(ctx, "grp_none", sqlusers.MemberChange{}, 1))
		}),
		unknown("Service.DeleteGroup", func(e *env, ctx context.Context) error { return e.svc.DeleteGroup(ctx, "grp_none", 1) }),
	)
}

func wantEnded(t *testing.T, err error) {
	t.Helper()
	wantErr(t, err, webapi.ErrSessionEnded, apperr.CodeUnauthenticated)
}

// A write stores nothing once the session or token that asks for it has ended,
// and works while it has not.
func TestWriteConfirmsTheCredential(t *testing.T) {
	t.Parallel()
	for _, c := range callerCases() {
		for _, by := range []string{bySession, byToken} {
			t.Run(c.method+" "+c.name+" "+by, func(t *testing.T) {
				t.Parallel()
				e := newCallerEnv(t)
				call := c.prepare(e.env)
				e.request(by, func(ctx context.Context, end func()) {
					end()
					e.rec.reset(false)
					before := e.dump() //nolint:contextcheck // reads with the test's context

					wantEnded(t, call(ctx))

					if after := e.dump(); after != before { //nolint:contextcheck // reads with the test's context
						t.Errorf("database changed:\n%s\nwas:\n%s", after, before)
					}
					if len(e.rec.got) != 0 {
						t.Errorf("recorded %+v", e.rec.got)
					}
				})
			})
			if c.name == "unknown target" {
				continue
			}
			t.Run(c.method+" "+c.name+" live "+by, func(t *testing.T) {
				t.Parallel()
				e := newCallerEnv(t)
				call := c.prepare(e.env)
				e.request(by, func(ctx context.Context, _ func()) { must(t, call(ctx)) })
			})
		}
	}
}

// CreateFirst has no accounts to sign in to, so the request's context outlives
// them here.
func TestCreateFirstConfirmsTheCredential(t *testing.T) {
	t.Parallel()
	for _, by := range []string{bySession, byToken} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			e := newCallerEnv(t)
			e.request(by, func(ctx context.Context, end func()) {
				end()
				_, err := e.db.Write().ExecContext(ctx, "DELETE FROM auth_users")
				must(t, err)
				before := e.dump() //nolint:contextcheck // reads with the test's context

				_, err = e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "alice", Password: "pw-alice"})

				wantEnded(t, err)
				if e.dump() != before { //nolint:contextcheck // reads with the test's context
					t.Error("database changed")
				}
			})
		})
	}
}

func TestCallerCheck(t *testing.T) {
	t.Parallel()
	t.Run("a check that cannot be made is no refusal", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		ctx := webapi.ContextWithCallerCheck(t.Context(), func(context.Context, session.Querier) error { return errBoom })
		before := e.dump()

		_, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "bob"})

		wantErr(t, err, errBoom, apperr.CodeInternal)
		if errors.Is(err, webapi.ErrSessionEnded) || e.dump() != before {
			t.Errorf("error = %v", err)
		}
	})
	// A custom WithCaller does not turn the check off.
	t.Run("with a caller of the application", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		admin := e.user("alice", "admin")
		ctx := webapi.ContextWithCallerCheck(as(t.Context(), admin.ID),
			func(context.Context, session.Querier) error { return webapi.ErrSessionEnded })

		_, err := e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "team"})
		wantEnded(t, err)

		_, err = e.svc.CreateGroup(webapi.ContextWithCallerCheck(ctx, nil), sqlusers.NewGroup{Name: "team"})
		must(t, err)
	})
}

// seen is what the functions of WithConfirm were called with.
type seen struct {
	calls  []sqlusers.Write
	order  []string
	refuse error
}

// confirmed gives the env a Service with two functions of WithConfirm.
func (e *env) confirmed(s *seen) {
	e.tb.Helper()
	add := func(name string) sqlusers.ServiceOption {
		return sqlusers.WithConfirm(func(ctx context.Context, tx *sqlitedb.Tx, w sqlusers.Write) error {
			var one int
			if err := tx.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
				return err
			}
			s.order = append(s.order, name)
			if name == "first" {
				s.calls = append(s.calls, w)
				return nil
			}
			return s.refuse
		})
	}
	var err error
	e.svc, err = sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions),
		sqlusers.WithRBAC(e.engine), sqlusers.WithHasher(plainHasher{}), sqlusers.WithCaller(callerFrom),
		add("first"), sqlusers.WithConfirm(nil), add("second"))
	must(e.tb, err)
}

func TestWithConfirm(t *testing.T) {
	t.Parallel()
	ops := map[string]sqlusers.Op{
		"Service.Create": sqlusers.OpCreate, "Service.CreateFirst": sqlusers.OpCreateFirst,
		"Service.Update": sqlusers.OpUpdate, "Service.Delete": sqlusers.OpDelete,
		"Service.ResetTwoFactor": sqlusers.OpResetTwoFactor, "Service.CreateGroup": sqlusers.OpCreateGroup,
		"Service.UpdateGroup": sqlusers.OpUpdateGroup, "Service.ChangeMembers": sqlusers.OpChangeMembers,
		"Service.DeleteGroup": sqlusers.OpDeleteGroup,
	}
	covered := map[sqlusers.Op]bool{}
	for _, c := range writeCases() {
		op, ok := ops[c.method]
		if !ok {
			continue
		}
		covered[op] = true
		t.Run(c.method+" "+c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := &seen{}
			e.confirmed(s)
			call := c.prepare(e)
			*s = seen{}

			must(t, call(t.Context()))

			if len(s.calls) != 1 || s.calls[0].Op != op || s.calls[0].HasCaller || s.calls[0].CallerID != "" {
				t.Fatalf("calls = %+v", s.calls)
			}
			creates := op == sqlusers.OpCreate || op == sqlusers.OpCreateFirst || op == sqlusers.OpCreateGroup
			if (s.calls[0].TargetID == "") != creates {
				t.Errorf("target = %q", s.calls[0].TargetID)
			}
			if want := c.name == "profile"; s.calls[0].ProfileOnly != want {
				t.Errorf("profile only = %t", s.calls[0].ProfileOnly)
			}
			if !slices.Equal(s.order, []string{"first", "second"}) {
				t.Errorf("order = %v", s.order)
			}
		})
	}
	if len(covered) != len(ops) {
		t.Errorf("covered %d of %d operations", len(covered), len(ops))
	}
}

func TestWithConfirmRefuses(t *testing.T) {
	t.Parallel()
	refusal := apperr.New(apperr.CodeRateLimited, "later")
	for _, c := range writeCases() {
		if !strings.HasPrefix(c.method, "Service.") {
			continue
		}
		t.Run(c.method+" "+c.name, func(t *testing.T) {
			t.Parallel()
			e, r := newRecordEnv(t)
			s := &seen{}
			e.confirmed(s)
			call := c.prepare(e)
			r.reset(false)
			s.refuse = refusal
			before := e.dump()

			wantErr(t, call(t.Context()), refusal, apperr.CodeRateLimited)

			if e.dump() != before || len(r.got) != 0 {
				t.Errorf("something happened: %+v", r.got)
			}
		})
	}
}

func TestWithConfirmWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.user("alice", "admin")
	s := &seen{}
	e.confirmed(s)

	// The target is as given, and the call comes before the lookup.
	s.refuse = errBoom
	err := e.svc.Delete(as(t.Context(), admin.ID), "usr_none", 1)
	if !errors.Is(err, errBoom) {
		t.Errorf("error = %v", err)
	}
	want := sqlusers.Write{Op: sqlusers.OpDelete, TargetID: "usr_none", HasCaller: true, CallerID: admin.ID}
	if len(s.calls) != 1 || s.calls[0] != want {
		t.Errorf("calls = %+v", s.calls)
	}

	// The check of the request comes first.
	*s = seen{}
	ctx := webapi.ContextWithCallerCheck(t.Context(),
		func(context.Context, session.Querier) error { return webapi.ErrSessionEnded })
	wantEnded(t, e.svc.Delete(ctx, admin.ID, admin.Version))
	if len(s.calls) != 0 {
		t.Errorf("calls = %+v", s.calls)
	}
}

func TestWithConfirmCreateFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := &seen{}
	e.confirmed(s)

	_, err := e.svc.CreateFirst(as(t.Context(), "setup"), sqlusers.NewAccount{Username: "alice", Password: "pw-alice"})
	must(t, err)
	want := sqlusers.Write{Op: sqlusers.OpCreateFirst, HasCaller: true, CallerID: "setup"}
	if len(s.calls) != 1 || s.calls[0] != want {
		t.Errorf("calls = %+v", s.calls)
	}
}

// Both the check of the request and WithConfirm run again when the database is
// busy.
func TestConfirmRunsAgainWhenBusy(t *testing.T) {
	t.Parallel()
	var busy atomic.Bool
	db := sqlitetest.Open(t, sqlitetest.TxMax(0), sqlitetest.CommitFault(func(name string) error {
		if name == "sqlusers.create_group" && busy.CompareAndSwap(true, false) {
			return sqlitetest.Busy()
		}
		return nil
	}))
	must(t, sqlstore.Install(t.Context(), db))
	must(t, sqlusers.Install(t.Context(), db))
	e := newEnvOn(t, db, policy(), storeOptions()...)
	s := &seen{}
	e.confirmed(s)
	checks := 0
	ctx := webapi.ContextWithCallerCheck(t.Context(), func(context.Context, session.Querier) error {
		checks++
		return nil
	})
	busy.Store(true)

	_, err := e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "team"})

	must(t, err)
	if checks != 2 || len(s.calls) != 2 {
		t.Errorf("checks = %d, calls = %d, want 2 of each", checks, len(s.calls))
	}
}
