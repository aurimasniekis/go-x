package sqlstore_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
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
	m, err := session.NewManager(sqlstore.Sessions(db))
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
	fmt.Println("user:", s.UserID, err)

	// Failed logins are throttled across restarts too.
	b := ratelimit.NewBackoff(sqlstore.Backoff(db))
	blocked, _, err := b.Blocked(ctx, "user:alice")
	fmt.Println("blocked:", blocked, err)

	// The periodic job.
	rep, err := sqlstore.Purge(ctx, db, time.Now(), sqlstore.PurgeOptions{SessionIdle: session.DefaultIdle})
	fmt.Println("purged sessions:", rep.Sessions, err)
	// Output:
	// user: alice <nil>
	// blocked: false <nil>
	// purged sessions: 0 <nil>
}
