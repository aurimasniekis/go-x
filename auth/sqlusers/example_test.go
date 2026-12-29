package sqlusers_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// check stops the example on an unexpected error.
func check(err error) {
	if err != nil {
		panic(err)
	}
}

// service is what a program builds at start: one database for the accounts,
// the sessions and the tokens.
type service struct {
	db     *sqlitedb.DB
	tokens *token.Manager[webapi.TokenScope]
	api    *webapi.API
	store  *sqlusers.Store
	users  *sqlusers.Service
	// What another Service on the same store needs.
	sessions *session.Manager
	engine   *rbac.Engine
	hasher   *password.Hasher
	close    func()
}

func newService(ctx context.Context, opts ...sqlusers.Option) service {
	dir, err := os.MkdirTemp("", "sqlusers-example")
	check(err)
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	check(err)
	check(sqlstore.Install(ctx, db))
	check(sqlusers.Install(ctx, db))

	store := sqlusers.New(db, append(opts, sqlusers.WithDefaultRole("viewer"))...)
	engine, err := rbac.New(ctx, rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{
		"admin":  {{Object: rbac.Wildcard, Action: rbac.Wildcard}},
		"editor": {{Object: "notes", Action: "write"}},
		"viewer": {{Object: "notes", Action: "read"}},
	}}, store)
	check(err)
	sessions, err := session.NewManager(sqlstore.Sessions(db), session.WithIDFunc(sqlstore.NewSessionID))
	check(err)
	tokens, err := token.NewManager(token.MustFormat("acme", "at"), sqlstore.Tokens[webapi.TokenScope](db),
		token.WithIDFunc(sqlstore.NewTokenID))
	check(err)
	// Small parameters keep the example quick; use password.New() as it is.
	hasher, err := password.New(password.WithParams(password.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 16, SaltLen: 16}))
	check(err)

	users, err := sqlusers.NewService(store,
		sqlusers.Policy{Admin: "admin", Roles: []rbac.Role{"admin", "editor", "viewer"}, Default: "viewer"},
		sqlusers.WithSessions(sessions),
		sqlusers.WithTokens(tokens),
		sqlusers.WithRBAC(engine),
		sqlusers.WithHasher(hasher),
	)
	check(err)
	api, err := webapi.New(webapi.Config{
		PublicURL:   "https://app.example.com",
		Users:       store,
		Sessions:    sessions,
		Tokens:      tokens,
		RBAC:        engine,
		Domain:      "app",
		Hasher:      hasher,
		RecoveryKey: []byte("0123456789abcdef0123456789abcdef"), // from your secret store
	})
	check(err)
	return service{db: db, tokens: tokens, api: api, store: store, users: users, sessions: sessions, engine: engine, hasher: hasher, close: func() {
		_ = db.Close()
		_ = os.RemoveAll(dir)
	}}
}

// Wire the store into auth/webapi and auth/rbac, and make the first
// administrator.
func Example() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	admin, err := s.users.CreateFirst(ctx, sqlusers.NewAccount{
		Username: "Alice", DisplayName: "Alice", Password: "correct horse battery staple",
	})
	fmt.Println(admin.Username, admin.Roles, err)

	// Without a principal in ctx this is a system call, and even that cannot
	// remove the last administrator.
	err = s.users.Delete(ctx, admin.ID, admin.Version)
	fmt.Println(errors.Is(err, sqlusers.ErrLastAdmin))
	// Output:
	// alice [admin] <nil>
	// true
}

type actorKey struct{}

// An audit entry is written in the transaction of the change it describes, so
// it is saved if and only if the change is. The actor comes from the context
// the caller gave the method.
func ExampleWithRecord() {
	record := func(ctx context.Context, tx *sqlitedb.Tx, c sqlusers.Recorded) error {
		actor, ok := ctx.Value(actorKey{}).(string)
		if !ok {
			return errors.New("no actor: refuse the change")
		}
		name := ""
		if c.Account != nil {
			name = c.Account.Username
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO audit_log (actor, action, username) VALUES (?, ?, ?)",
			actor, string(c.Action), name); err != nil {
			return err
		}
		// Effects outside the database wait for the commit.
		tx.AfterCommit(func() { fmt.Println(actor, c.Action, name, c.PasswordChanged) })
		return nil
	}

	ctx := context.Background()
	s := newService(ctx, sqlusers.WithRecord(record))
	defer s.close()
	check(s.db.Tx(ctx, "app.schema", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE audit_log (actor TEXT, action TEXT, username TEXT)")
		return err
	}))

	as := context.WithValue(ctx, actorKey{}, "setup")
	_, err := s.users.Create(as, sqlusers.NewAccount{Username: "bob", Password: "correct horse battery staple"})
	check(err)

	// An error rolls the change back.
	_, err = s.users.Create(ctx, sqlusers.NewAccount{Username: "carol"})
	fmt.Println(err != nil)
	list, err := s.users.List(ctx, sqlusers.Filter{})
	fmt.Println(len(list), err)
	// Output:
	// setup account.created bob true
	// true
	// 1 <nil>
}

// An account can be prepared before its owner may use it: it is stored
// disabled, so it cannot sign in until it is enabled.
func ExampleService_Create_disabled() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	bob, err := s.users.Create(ctx, sqlusers.NewAccount{
		Username: "bob", Password: "correct horse battery staple", Disabled: true,
	})
	fmt.Println(bob.Disabled, err)
	_, err = s.store.UserByUsername(ctx, "bob") // what a sign-in looks up
	fmt.Println(errors.Is(err, webapi.ErrNotFound))

	enable := false
	bob, err = s.users.Update(ctx, bob.ID, sqlusers.Change{Disabled: &enable}, bob.Version)
	fmt.Println(bob.Disabled, err)
	// Output:
	// true <nil>
	// true
	// false <nil>
}

// GetTx reads an account inside a transaction, here from a WithRecord
// function, next to the count of revoked tokens.
func ExampleService_GetTx() {
	var users *sqlusers.Service
	record := func(ctx context.Context, tx *sqlitedb.Tx, c sqlusers.Recorded) error {
		if c.Action != sqlusers.ActionAccountDisabled {
			return nil
		}
		// The change is not committed yet, and GetTx already sees it.
		a, err := users.GetTx(ctx, tx, c.Account.ID)
		if err != nil {
			return err
		}
		fmt.Println(a.Username, a.Disabled, a.EffectiveRoles, c.RevokedTokens)
		return nil
	}

	ctx := context.Background()
	s := newService(ctx, sqlusers.WithRecord(record))
	defer s.close()
	users = s.users

	bob, err := users.Create(ctx, sqlusers.NewAccount{Username: "bob", Roles: []rbac.Role{"editor"}})
	check(err)
	_, _, err = s.tokens.Issue(ctx, token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: bob.ID})
	check(err)
	disabled := true
	_, err = users.Update(ctx, bob.ID, sqlusers.Change{Disabled: &disabled}, bob.Version)
	check(err)
	// Output:
	// bob true [editor] 1
}

// Groups give their roles to their members.
func ExampleService_ChangeMembers() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	bob, err := s.users.Create(ctx, sqlusers.NewAccount{Username: "bob", Roles: []rbac.Role{"viewer"}})
	check(err)
	writers, err := s.users.CreateGroup(ctx, sqlusers.NewGroup{Name: "Writers", Roles: []rbac.Role{"editor"}})
	check(err)
	writers, err = s.users.ChangeMembers(ctx, writers.ID, sqlusers.MemberChange{Add: []string{bob.ID}}, writers.Version)
	fmt.Println(writers.Name, writers.Members, err)

	bob, err = s.users.Get(ctx, bob.ID)
	fmt.Println(bob.Roles, bob.EffectiveRoles, err)
	// Output:
	// Writers 1 <nil>
	// [viewer] [editor viewer] <nil>
}

// An update names the version it was made from, so two administrators cannot
// overwrite each other.
func ExampleService_Update() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	bob, err := s.users.Create(ctx, sqlusers.NewAccount{Username: "bob"})
	check(err)
	email := "Bob@EXAMPLE.com"
	saved, err := s.users.Update(ctx, bob.ID, sqlusers.Change{Email: &email}, bob.Version)
	fmt.Println(saved.Email, saved.Version, err)

	disabled := true
	_, err = s.users.Update(ctx, bob.ID, sqlusers.Change{Disabled: &disabled}, bob.Version)
	fmt.Println(errors.Is(err, sqlusers.ErrVersion))
	// Output:
	// Bob@example.com 2 <nil>
	// true
}

// When an account may be in someone else's hands, a password reset can end
// all of its access at once: sessions, API tokens and, through WithRevoke,
// whatever else the application gives out.
func ExampleService_Update_endAccess() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	bob, err := s.users.Create(ctx, sqlusers.NewAccount{Username: "bob", Password: "correct horse battery staple"})
	check(err)
	secret, _, err := s.tokens.Issue(ctx, token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: bob.ID})
	check(err)

	// A plain reset leaves the user's scripts working.
	next := "a new and long password"
	bob, err = s.users.Update(ctx, bob.ID, sqlusers.Change{Password: &next}, bob.Version)
	check(err)
	_, err = s.tokens.Authenticate(ctx, secret, netip.Addr{})
	fmt.Println(err == nil)

	next = "another long password"
	_, err = s.users.Update(ctx, bob.ID, sqlusers.Change{Password: &next, EndAccess: true}, bob.Version)
	check(err)
	_, err = s.tokens.Authenticate(ctx, secret, netip.Addr{})
	fmt.Println(err == nil)
	// Output:
	// true
	// false
}

// A two-factor reset takes the same step as an option. It ends all access even
// when the account had no second factor.
func ExampleWithEndAccess() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	bob, err := s.users.Create(ctx, sqlusers.NewAccount{Username: "bob"})
	check(err)
	secret, _, err := s.tokens.Issue(ctx, token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: bob.ID})
	check(err)

	_, err = s.users.ResetTwoFactor(ctx, bob.ID, sqlusers.WithEndAccess())
	check(err)
	_, err = s.tokens.Authenticate(ctx, secret, netip.Addr{})
	fmt.Println(err == nil)
	// Output: false
}

// WithConfirm adds a rule of the application to every write, inside its
// transaction. This one refuses system calls, except the one that makes the
// first account.
func ExampleWithConfirm() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	users, err := sqlusers.NewService(s.store,
		sqlusers.Policy{Admin: "admin", Roles: []rbac.Role{"admin", "viewer"}, Default: "viewer"},
		sqlusers.WithSessions(s.sessions),
		sqlusers.WithRBAC(s.engine),
		sqlusers.WithHasher(s.hasher),
		sqlusers.WithConfirm(func(_ context.Context, _ *sqlitedb.Tx, w sqlusers.Write) error {
			if !w.HasCaller && w.Op != sqlusers.OpCreateFirst {
				return apperr.New(apperr.CodeForbidden, "sign in first")
			}
			return nil
		}),
	)
	check(err)

	admin, err := users.CreateFirst(ctx, sqlusers.NewAccount{Username: "alice", Password: "correct horse battery staple"})
	fmt.Println(admin.Username, err)
	_, err = users.Create(ctx, sqlusers.NewAccount{Username: "bob"})
	fmt.Println(apperr.CodeOf(err))
	// Output:
	// alice <nil>
	// forbidden
}

// Managers may administer users like administrators, but cannot touch an
// administrator or make one.
func ExamplePolicy_managers() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	users, err := sqlusers.NewService(s.store,
		sqlusers.Policy{
			Admin: "admin", Roles: []rbac.Role{"admin", "editor", "viewer"}, Default: "viewer",
			Managers: []rbac.Role{"editor"},
		},
		sqlusers.WithSessions(s.sessions),
		sqlusers.WithRBAC(s.engine),
		// Here the signed-in account comes from the application.
		sqlusers.WithCaller(func(ctx context.Context) (string, bool) {
			id, ok := ctx.Value(actorKey{}).(string)
			return id, ok
		}),
	)
	check(err)

	admin, err := users.Create(ctx, sqlusers.NewAccount{Username: "alice", Roles: []rbac.Role{"admin"}})
	check(err)
	lead, err := users.Create(ctx, sqlusers.NewAccount{Username: "lea", Roles: []rbac.Role{"editor"}})
	check(err)

	as := context.WithValue(ctx, actorKey{}, lead.ID)
	_, err = users.Create(as, sqlusers.NewAccount{Username: "bob", Roles: []rbac.Role{"editor"}})
	fmt.Println(err)
	_, err = users.Create(as, sqlusers.NewAccount{Username: "eve", Roles: []rbac.Role{"admin"}})
	fmt.Println(errors.Is(err, sqlusers.ErrNotAdmin))
	err = users.Delete(as, admin.ID, admin.Version)
	fmt.Println(errors.Is(err, sqlusers.ErrNotAdmin))
	// Output:
	// <nil>
	// true
	// true
}

// An app marks an address as verified after the person proved it is theirs,
// for example with a link sent to it. A link for an address the account no
// longer has verifies nothing.
func ExampleStore_MarkEmailVerified() {
	ctx := context.Background()
	s := newService(ctx)
	defer s.close()

	bob, err := s.users.Create(ctx, sqlusers.NewAccount{Username: "bob", Email: "bob@example.com"})
	check(err)
	sentTo := bob.Email // the link carries the user ID and this address
	check(s.store.MarkEmailVerified(ctx, bob.ID, sentTo))
	bob, err = s.users.Get(ctx, bob.ID)
	fmt.Println(!bob.EmailVerifiedAt.IsZero(), err)

	email := "new@example.com"
	bob, err = s.users.Update(ctx, bob.ID, sqlusers.Change{Email: &email}, bob.Version)
	fmt.Println(!bob.EmailVerifiedAt.IsZero(), err)
	err = s.store.MarkEmailVerified(ctx, bob.ID, sentTo)
	fmt.Println(errors.Is(err, sqlusers.ErrEmailChanged))
	// Output:
	// true <nil>
	// false <nil>
	// true
}

// Apps that keep their own migrations copy the SQL and check the result with
// Verify.
func ExampleSchemaFor() {
	script, err := sqlusers.SchemaFor(sqlusers.WithTables(sqlusers.Tables{Groups: "teams"}))
	fmt.Println(len(script) > 0, err)
	_, err = sqlusers.SchemaFor(sqlusers.WithTables(sqlusers.Tables{Groups: "my teams"}))
	fmt.Println(errors.Is(err, sqlusers.ErrInvalidOption))
	// Output:
	// true <nil>
	// true
}
