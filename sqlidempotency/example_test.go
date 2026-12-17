package sqlidempotency_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/humakit"
	"github.com/aurimasniekis/go-x/sqlidempotency"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleDir returns a new temporary directory for an example's database; the
// operating system cleans it up.
func exampleDir() string {
	dir, err := os.MkdirTemp("", "sqlidempotency-example-")
	if err != nil {
		panic(err)
	}
	return dir
}

// Replay a repeated request from SQLite, also after a restart.
func Example() {
	ctx := context.Background()
	path := filepath.Join(exampleDir(), "idempotency.db")

	handle := func() {
		db, err := sqlitedb.Open(ctx, path)
		if err != nil {
			fmt.Println(err)
			return
		}
		defer func() { _ = db.Close() }()
		if err := sqlidempotency.Install(ctx, db); err != nil {
			fmt.Println(err)
			return
		}
		store, err := sqlidempotency.New(db, sqlidempotency.WithTTL(48*time.Hour))
		if err != nil {
			fmt.Println(err)
			return
		}
		ix := &humakit.Idempotency{Store: store}
		order, replayed, err := humakit.Idempotent(ctx, ix, "user-1:create-order", "key-12345678",
			map[string]string{"item": "book"},
			func() (map[string]string, error) { return map[string]string{"id": "ord_1"}, nil })
		fmt.Println(order["id"], replayed, err)
	}
	handle()
	handle() // a new process opens the same file and replays the result
	// Output:
	// ord_1 false <nil>
	// ord_1 true <nil>
}

// Purge deletes the records that have expired.
func ExampleStore_Purge() {
	ctx := context.Background()
	db, err := sqlitedb.Open(ctx, filepath.Join(exampleDir(), "purge.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	_ = sqlidempotency.Install(ctx, db)

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store, _ := sqlidempotency.New(db, sqlidempotency.WithTTL(time.Hour), sqlidempotency.WithClock(func() time.Time { return now }))
	_ = store.Put(ctx, "key", humakit.IdempotencyRecord{Body: []byte("{}")})

	now = now.Add(2 * time.Hour)
	n, err := store.Purge(ctx)
	fmt.Println(n, err)
	// Output: 1 <nil>
}

// Install fails when the table exists with other columns.
func ExampleInstall() {
	ctx := context.Background()
	db, err := sqlitedb.Open(ctx, filepath.Join(exampleDir(), "install.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	_, _ = db.Write().ExecContext(ctx, "CREATE TABLE http_idempotency (key TEXT PRIMARY KEY, at_us INTEGER)")
	err = sqlidempotency.Install(ctx, db)
	fmt.Println(err != nil)
	// Output: true
}
