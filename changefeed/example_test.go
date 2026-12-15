package changefeed_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleDB opens a throwaway database with the changefeed schema.
func exampleDB(ctx context.Context) (*sqlitedb.DB, func(), error) {
	dir, err := os.MkdirTemp("", "changefeed-example")
	if err != nil {
		return nil, nil, err
	}
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	if err := changefeed.Install(ctx, db.Write()); err != nil {
		_ = db.Close()
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	return db, func() { _ = db.Close(); _ = os.RemoveAll(dir) }, nil
}

// A Recorder writes the change inside the caller's transaction, so the log
// entry commits or rolls back together with the data it describes. Since
// reads the log back.
func ExampleRecorder_Record() {
	ctx := context.Background()
	db, cleanup, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()

	bus := pubsub.New[changefeed.Change]()
	rec := changefeed.NewRecorder(bus)

	err = db.Tx(ctx, "create-doc", func(tx *sqlitedb.Tx) error {
		// ... INSERT the document here, in the same transaction ...
		_, err := rec.Record(ctx, tx, changefeed.Change{
			Type: "doc", ID: "d1", Action: changefeed.Created, Version: 1,
		})
		return err
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	changes, err := changefeed.Since(ctx, db.Read(), 0, 100)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, c := range changes {
		fmt.Println(c.Seq, c.Type, c.ID, c.Action, c.Version)
	}
	// Output: 1 doc d1 created 1
}

// Prune drops old entries. A client whose position was pruned away receives
// a gap event and must re-list instead of trusting its cache.
func ExamplePrune() {
	ctx := context.Background()
	db, cleanup, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	rec := changefeed.NewRecorder(nil)
	err = db.Tx(ctx, "seed", func(tx *sqlitedb.Tx) error {
		for _, id := range []string{"a", "b", "c"} {
			if _, err := rec.Record(ctx, tx, changefeed.Change{Type: "doc", ID: id, Action: changefeed.Updated}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	removed, _ := changefeed.Prune(ctx, db.Write(), 3) // keep seq 3 and later
	oldest, _ := changefeed.Oldest(ctx, db.Read())
	latest, _ := changefeed.Latest(ctx, db.Read())
	fmt.Println(removed, oldest, latest)
	// Output: 2 3 3
}

// Handler serves the log as Server-Sent Events. A reconnecting client sends
// its last position (here after=1) and gets everything retained after it; a
// pruned position would be answered with a gap event first.
func ExampleHandler() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, cleanup, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()

	bus := pubsub.New[changefeed.Change]()
	// A fixed clock keeps the output stable; the default is time.Now.
	rec := changefeed.NewRecorder(bus, changefeed.WithClock(func() time.Time { return time.UnixMilli(1000) }))
	err = db.Tx(ctx, "seed", func(tx *sqlitedb.Tx) error {
		for _, id := range []string{"d1", "d2"} {
			if _, err := rec.Record(ctx, tx, changefeed.Change{Type: "doc", ID: id, Action: changefeed.Created}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	// Authenticate in a middleware in front of the handler, and use
	// WithFilter to hide changes the caller may not see.
	srv := httptest.NewServer(changefeed.Handler(db.Read(), bus))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?after=1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // example
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() && sc.Text() != "" { // one frame ends at the blank line
		fmt.Println(sc.Text())
	}
	// Output:
	// event: change
	// id: 2
	// data: {"seq":2,"at":1000,"type":"doc","id":"d2","action":"created"}
}

// Verify checks an existing table against the schema; use it after copying
// Schema into your own migrations. A table with other columns is reported
// with ErrSchemaMismatch.
func ExampleVerify() {
	ctx := context.Background()
	db, cleanup, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	fmt.Println(changefeed.Verify(ctx, db.Read()))
	// Output: <nil>
}

// A Table names a non-default changes table. Give the Recorder and the
// Handler the same name with WithTable and WithStreamTable.
func ExampleTable() {
	ctx := context.Background()
	db, cleanup, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()

	orders := changefeed.Table("order_changes")
	if err := orders.Install(ctx, db.Write()); err != nil {
		fmt.Println(err)
		return
	}
	rec := changefeed.NewRecorder(nil, changefeed.WithTable("order_changes"))
	err = db.Tx(ctx, "create-order", func(tx *sqlitedb.Tx) error {
		_, err := rec.Record(ctx, tx, changefeed.Change{Type: "order", ID: "o1", Action: changefeed.Created})
		return err
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	latest, _ := orders.Latest(ctx, db.Read())
	fmt.Println(latest)
	// Output: 1
}

// WithPollEvery lets a stream see rows written by another process, such as
// a CLI on the same SQLite file, whose commits never wake this process's bus.
func ExampleWithPollEvery() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, cleanup, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	srv := httptest.NewServer(changefeed.Handler(db.Read(), nil, changefeed.WithPollEvery(10*time.Millisecond)))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?live=1", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // example
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() && sc.Text() != "" { // skip the position frame
	}

	// Another process commits a change; no bus is involved.
	_, err = db.Write().ExecContext(ctx,
		"INSERT INTO changes (at, type, id, action) VALUES (1000, 'doc', 'd1', 'created')")
	if err != nil {
		fmt.Println(err)
		return
	}
	for sc.Scan() && sc.Text() != "" {
		fmt.Println(sc.Text())
	}
	// Output:
	// event: change
	// id: 1
	// data: {"seq":1,"at":1000,"type":"doc","id":"d1","action":"created"}
}
