package sqlusers_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

const domain = "app"

// plainHasher stands in for password.Hasher where its cost would only slow
// the tests down.
type plainHasher struct{}

func (plainHasher) Hash(_ context.Context, pw string) (string, error) { return "hashed:" + pw, nil }

type callerKey struct{}

func as(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callerKey{}, id)
}

func callerFrom(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(callerKey{}).(string)
	return id, ok
}

func rbacPolicy() rbac.Policy {
	p := func(o string) []rbac.Permission { return []rbac.Permission{{Object: o, Action: "use"}} }
	return rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{
		"admin": p("admin"), "member": p("member"), "editor": p("editor"), "viewer": p("viewer"), "root": p("root"),
	}}
}

func policy() sqlusers.Policy {
	return sqlusers.Policy{
		Admin: "admin", Roles: []rbac.Role{"admin", "member", "editor", "viewer"}, Default: "member", Domain: domain,
	}
}

type env struct {
	tb       testing.TB
	db       *sqlitedb.DB
	store    *sqlusers.Store
	svc      *sqlusers.Service
	engine   *rbac.Engine
	sessions *session.Manager
	tokens   *token.Manager[string]

	// Set to make a revoker or the reload fail.
	failSessions, failTokens, failRevoke, failReload atomic.Bool

	subjects atomic.Int64

	mu      sync.Mutex
	revoked []string // "userID reason" per WithRevoke call
}

var errBoom = errors.New("boom")

type sessionRevoker struct{ e *env }

func (r sessionRevoker) RevokeUserTx(ctx context.Context, q session.TxQuerier, userID, exceptID, reason string) (int64, error) {
	n, err := r.e.sessions.RevokeUserTx(ctx, q, userID, exceptID, reason)
	if err == nil && r.e.failSessions.Load() {
		err = errBoom
	}
	return n, err
}

type tokenRevoker struct{ e *env }

func (r tokenRevoker) RevokeOwnerTx(ctx context.Context, q token.Querier, ownerID string) (int64, error) {
	n, err := r.e.tokens.RevokeOwnerTx(ctx, q, ownerID)
	if err == nil && r.e.failTokens.Load() {
		err = errBoom
	}
	return n, err
}

type reloader struct{ e *env }

func (r reloader) Reload(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.e.failReload.Load() {
		return errBoom
	}
	return r.e.engine.Reload(ctx)
}

// openDB turns the write-lock guard off: it is a time limit, which a slow
// disk under many parallel tests can pass.
func openDB(tb testing.TB, opts ...sqlitetest.Option) *sqlitedb.DB {
	tb.Helper()
	return sqlitetest.Open(tb, append([]sqlitetest.Option{sqlitetest.TxMax(0)}, opts...)...)
}

func newDB(tb testing.TB, opts ...sqlusers.Option) *sqlitedb.DB {
	tb.Helper()
	db := openDB(tb)
	if err := sqlstore.Install(tb.Context(), db); err != nil {
		tb.Fatal(err)
	}
	if err := sqlusers.Install(tb.Context(), db, opts...); err != nil {
		tb.Fatal(err)
	}
	return db
}

func storeOptions() []sqlusers.Option {
	return []sqlusers.Option{sqlusers.WithDomain(domain), sqlusers.WithDefaultRole("member")}
}

func newEnv(tb testing.TB) *env {
	tb.Helper()
	return newEnvOn(tb, newDB(tb), policy(), storeOptions()...)
}

func newEnvOn(tb testing.TB, db *sqlitedb.DB, p sqlusers.Policy, opts ...sqlusers.Option) *env {
	tb.Helper()
	e := &env{tb: tb, db: db, store: sqlusers.New(db, opts...)}
	var err error
	if e.engine, err = rbac.New(tb.Context(), rbacPolicy(), e.store); err != nil {
		tb.Fatal(err)
	}
	if e.sessions, err = session.NewManager(sqlstore.Sessions(db), session.WithIDFunc(sqlstore.NewSessionID)); err != nil {
		tb.Fatal(err)
	}
	if e.tokens, err = token.NewManager(token.MustFormat("acme", "at"), sqlstore.Tokens[string](db),
		token.WithIDFunc(sqlstore.NewTokenID)); err != nil {
		tb.Fatal(err)
	}
	e.svc, err = sqlusers.NewService(e.store, p,
		sqlusers.WithSessions(sessionRevoker{e}),
		sqlusers.WithTokens(tokenRevoker{e}),
		sqlusers.WithRevoke(func(_ context.Context, _ *sqlitedb.Tx, userID, reason string) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.revoked = append(e.revoked, userID+" "+reason)
			if e.failRevoke.Load() {
				return errBoom
			}
			return nil
		}),
		sqlusers.WithRBAC(reloader{e}),
		sqlusers.WithHasher(plainHasher{}),
		sqlusers.WithCaller(callerFrom),
	)
	if err != nil {
		tb.Fatal(err)
	}
	return e
}

// user creates an account with a password, as a system call.
func (e *env) user(name string, roles ...rbac.Role) sqlusers.Account {
	e.tb.Helper()
	a, err := e.svc.Create(e.tb.Context(), sqlusers.NewAccount{Username: name, Password: "pw-" + name, Roles: roles})
	if err != nil {
		e.tb.Fatalf("Create(%s): %v", name, err)
	}
	return a
}

// sso creates an account without a password and with one linked identity.
func (e *env) sso(name string, roles ...rbac.Role) sqlusers.Account {
	e.tb.Helper()
	a, err := e.svc.Create(e.tb.Context(), sqlusers.NewAccount{Username: name, Roles: roles})
	if err != nil {
		e.tb.Fatalf("Create(%s): %v", name, err)
	}
	if err := e.store.LinkIdentity(e.tb.Context(), a.ID, "https://idp.example", name); err != nil {
		e.tb.Fatal(err)
	}
	return a
}

func (e *env) group(name string, roles []rbac.Role, members ...sqlusers.Account) sqlusers.Group {
	e.tb.Helper()
	g, err := e.svc.CreateGroup(e.tb.Context(), sqlusers.NewGroup{Name: name, Roles: roles})
	if err != nil {
		e.tb.Fatalf("CreateGroup(%s): %v", name, err)
	}
	if len(members) == 0 {
		return g
	}
	var add []string
	for i := range members {
		add = append(add, members[i].ID)
	}
	if g, err = e.svc.ChangeMembers(e.tb.Context(), g.ID, sqlusers.MemberChange{Add: add}, g.Version); err != nil {
		e.tb.Fatalf("ChangeMembers(%s): %v", name, err)
	}
	return g
}

func (e *env) get(id string) sqlusers.Account {
	e.tb.Helper()
	a, err := e.svc.Get(e.tb.Context(), id)
	if err != nil {
		e.tb.Fatal(err)
	}
	return a
}

func (e *env) getGroup(id string) sqlusers.Group {
	e.tb.Helper()
	g, err := e.svc.Group(e.tb.Context(), id)
	if err != nil {
		e.tb.Fatal(err)
	}
	return g
}

// current reads the account with the context of the call that follows.
func (e *env) current(ctx context.Context, id string) sqlusers.Account {
	e.tb.Helper()
	a, err := e.svc.Get(ctx, id)
	if err != nil {
		e.tb.Fatal(err)
	}
	return a
}

func (e *env) currentGroup(ctx context.Context, id string) sqlusers.Group {
	e.tb.Helper()
	g, err := e.svc.Group(ctx, id)
	if err != nil {
		e.tb.Fatal(err)
	}
	return g
}

func (e *env) update(ctx context.Context, id string, c sqlusers.Change) error {
	e.tb.Helper()
	_, err := e.svc.Update(ctx, id, c, e.current(ctx, id).Version)
	return err
}

func (e *env) updateGroup(ctx context.Context, id string, c sqlusers.GroupChange) error {
	e.tb.Helper()
	_, err := e.svc.UpdateGroup(ctx, id, c, e.currentGroup(ctx, id).Version)
	return err
}

func (e *env) members(ctx context.Context, id string, c sqlusers.MemberChange) error {
	e.tb.Helper()
	_, err := e.svc.ChangeMembers(ctx, id, c, e.currentGroup(ctx, id).Version)
	return err
}

func (e *env) deleteUser(ctx context.Context, id string) error {
	e.tb.Helper()
	return e.svc.Delete(ctx, id, e.current(ctx, id).Version)
}

func (e *env) deleteGroup(ctx context.Context, id string) error {
	e.tb.Helper()
	return e.svc.DeleteGroup(ctx, id, e.currentGroup(ctx, id).Version)
}

// signIn gives the account a session and an API token and returns a check
// that reports whether each still authenticates.
func (e *env) signIn(userID string) (alive func() (sessionOK, tokenOK bool)) {
	e.tb.Helper()
	ctx := e.tb.Context()
	st, _, err := e.sessions.Create(ctx, session.CreateInput{UserID: userID, Method: "password"})
	if err != nil {
		e.tb.Fatal(err)
	}
	tt, _, err := e.tokens.Issue(ctx, token.IssueInput[string]{Name: "ci", OwnerID: userID})
	if err != nil {
		e.tb.Fatal(err)
	}
	return func() (bool, bool) {
		_, serr := e.sessions.Authenticate(ctx, st)
		_, terr := e.tokens.Authenticate(ctx, tt, netip.Addr{})
		return serr == nil, terr == nil
	}
}

// dump returns every row of the accounts' and the auth managers' tables, to
// check that a refused change left the database alone.
func (e *env) dump() string {
	e.tb.Helper()
	var b strings.Builder
	for _, table := range []string{
		"auth_users", "auth_user_roles", "auth_groups", "auth_group_roles", "auth_group_members",
		"auth_user_identities", "auth_user_recovery_codes", "auth_sessions", "auth_api_tokens",
	} {
		rows, err := e.db.Read().QueryContext(e.tb.Context(), "SELECT * FROM "+table)
		if err != nil {
			e.tb.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			e.tb.Fatal(err)
		}
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				e.tb.Fatal(err)
			}
			var l strings.Builder
			for i, v := range vals {
				if cols[i] != "last_seen_at" && cols[i] != "last_used_at" {
					l.WriteString(cols[i] + "=" + sprint(v) + " ")
				}
			}
			lines = append(lines, l.String())
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			e.tb.Fatal(err)
		}
		slices.Sort(lines)
		b.WriteString(table + ":\n" + strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}

func wantErr(tb testing.TB, err, sentinel error, code apperr.Code) {
	tb.Helper()
	if !errors.Is(err, sentinel) {
		tb.Fatalf("error = %v, want %v", err, sentinel)
	}
	if got := apperr.CodeOf(err); got != code {
		tb.Fatalf("code of %v = %s, want %s", err, got, code)
	}
}

func must(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func roles(r ...rbac.Role) *[]rbac.Role { return new(append([]rbac.Role{}, r...)) }

func ids(s ...string) *[]string { return new(append([]string{}, s...)) }

// newSubject returns a new SSO subject.
func (e *env) newSubject() string { return strconv.FormatInt(e.subjects.Add(1), 10) }

func claimsFor(subject string) oidc.Claims {
	return oidc.Claims{Issuer: "https://idp.example", Subject: subject, PreferredUsername: "sso"}
}

func sprint(v any) string { return fmt.Sprintf("%v", v) }
