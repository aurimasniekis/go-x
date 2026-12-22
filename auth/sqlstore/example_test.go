package sqlstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Open the database, create the tables, and give the auth managers their
// stores. A periodic job then calls [sqlstore.Purge].
func Example() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	if err := sqlstore.Install(ctx, db); err != nil {
		fmt.Println(err)
		return
	}

	// Sessions survive restarts and are shared by every process.
	m, err := session.NewManager(sqlstore.Sessions(db), session.WithIDFunc(sqlstore.NewSessionID))
	if err != nil {
		fmt.Println(err)
		return
	}
	tok, _, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password"})
	if err != nil {
		fmt.Println(err)
		return
	}
	s, err := m.Authenticate(ctx, tok)
	fmt.Println("user:", s.UserID, strings.HasPrefix(s.ID, "ses_"), err)

	// Failed logins are throttled across restarts too.
	b := ratelimit.NewBackoff(sqlstore.Backoff(db))
	blocked, _, err := b.Blocked(ctx, "user:alice")
	fmt.Println("blocked:", blocked, err)

	// The periodic job.
	rep, err := sqlstore.Purge(ctx, db, time.Now(), sqlstore.PurgeOptions{SessionIdle: session.DefaultIdle})
	fmt.Println("purged sessions:", rep.Sessions, err)
	// Output:
	// user: alice true <nil>
	// blocked: false <nil>
	// purged sessions: 0 <nil>
}

// A manager that retains ended sessions needs the same duration in Purge,
// which otherwise deletes revoked sessions at once.
func ExamplePurge() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	if err := sqlstore.Install(ctx, db); err != nil {
		fmt.Println(err)
		return
	}

	const retention = 30 * 24 * time.Hour
	m, err := session.NewManager(sqlstore.Sessions(db), session.WithRetention(retention))
	if err != nil {
		fmt.Println(err)
		return
	}
	tok, _, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password"})
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := m.Revoke(ctx, tok, "logout"); err != nil {
		fmt.Println(err)
		return
	}

	opts := sqlstore.PurgeOptions{SessionIdle: session.DefaultIdle, SessionRetention: retention}
	rep, err := sqlstore.Purge(ctx, db, time.Now(), opts)
	fmt.Println("today:", rep.Sessions, err)
	rep, err = sqlstore.Purge(ctx, db, time.Now().Add(retention+time.Hour), opts)
	fmt.Println("after the retention:", rep.Sessions, err)
	// Output:
	// today: 0 <nil>
	// after the retention: 1 <nil>
}

// Tokens with a public identifier can be looked up without the token.
func ExampleTokenStore_ByPublicID() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	if err := sqlstore.Install(ctx, db); err != nil {
		fmt.Println(err)
		return
	}

	store := sqlstore.Tokens[struct{}](db)
	m, err := token.NewManager[struct{}](token.MustPublicIDFormat("acme", "at"), store,
		token.WithIDFunc(sqlstore.NewTokenID))
	if err != nil {
		fmt.Println(err)
		return
	}
	_, rec, err := m.Issue(ctx, token.IssueInput[struct{}]{OwnerID: "alice", Name: "ci"})
	if err != nil {
		fmt.Println(err)
		return
	}
	found, err := store.ByPublicID(ctx, rec.PublicID)
	fmt.Println(found.Name, found.ID == rec.ID, err)
	// Output:
	// ci true <nil>
}

// Install under other table names, and check a schema that the application
// created itself, as its migrations do.
func ExampleVerify() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	tables := sqlstore.WithTables(sqlstore.Tables{Sessions: "app_sessions"})
	script, err := sqlstore.SchemaFor(tables) // the SQL to put in a migration
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := db.Write().ExecContext(ctx, script); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("verify custom names:", sqlstore.Verify(ctx, db, tables))
	// The default names were never created.
	fmt.Println("verify default names:", errors.Is(sqlstore.Verify(ctx, db), sqlitedb.ErrTableMissing))
	// Output:
	// verify custom names: <nil>
	// verify default names: true
}

// An application that only signs users in with OpenID Connect needs one table.
func ExampleWithStores() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	only := sqlstore.WithStores(sqlstore.StoreOIDCStates)
	if err := sqlstore.Install(ctx, db, only); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("verify the OIDC states:", sqlstore.Verify(ctx, db, only))
	fmt.Println("sessions table missing:", errors.Is(sqlstore.Verify(ctx, db), sqlitedb.ErrTableMissing))
	// Output:
	// verify the OIDC states: <nil>
	// sessions table missing: true
}
