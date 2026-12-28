package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	_ "modernc.org/sqlite" // the example opens an in-memory database

	"github.com/aurimasniekis/go-x/outbox"
)

// printPublisher stands in for a message broker client.
type printPublisher struct{}

func (printPublisher) Publish(_ context.Context, m outbox.Message) error {
	fmt.Printf("%s %s %s\n", m.Subject, m.Headers["tenant"], m.Payload)
	return nil
}

// Enqueue inside the business transaction, then let a relay publish after it
// commits. A rolled-back transaction would leave no message behind.
func Example() {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:outbox-example?mode=memory&cache=shared")
	if err != nil {
		panic(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if err := outbox.Install(ctx, db); err != nil {
		panic(err)
	}
	relay, err := outbox.NewRelay(db, printPublisher{})
	if err != nil {
		panic(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		panic(err)
	}
	// ... business writes on tx ...
	_, err = outbox.Enqueue(ctx, tx, outbox.Message{
		Subject: "orders.created",
		Headers: map[string]string{"tenant": "acme"},
		Payload: []byte(`{"order":42}`),
	})
	if err != nil {
		panic(err)
	}
	if err := tx.Commit(); err != nil {
		panic(err)
	}
	relay.Kick() // or enqueue with outbox.WithRelay on a sqlitedb transaction

	published, failed, err := relay.Once(ctx)
	fmt.Println(published, failed, err)
	st, _ := relay.Status(ctx)
	fmt.Println(st.Pending, st.Published)
	// Output:
	// orders.created acme {"order":42}
	// 1 0 <nil>
	// 0 1
}

// A failing publisher backs off; the status shows the retry.
func ExampleRelay_Status() {
	ctx := context.Background()
	db, _ := sql.Open("sqlite", "file:outbox-status?mode=memory&cache=shared")
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_ = outbox.Install(ctx, db)
	relay, _ := outbox.NewRelay(db, failing{})
	_, _ = outbox.Enqueue(ctx, db, outbox.Message{ID: "m1", Subject: "s"})
	_, failed, _ := relay.Once(ctx)
	st, _ := relay.Status(ctx)
	fmt.Println(failed, st.Pending, st.Retrying, st.LastError)
	// Output: 1 1 1 broker down
}

type failing struct{}

func (failing) Publish(context.Context, outbox.Message) error { return errors.New("broker down") }

// Install fails clearly when a table of the same name has other columns, and
// Verify checks a table an app created from Schema in its own migrations.
// Another table name goes through outbox.Table and the WithTable options.
func ExampleInstall() {
	ctx := context.Background()
	db, _ := sql.Open("sqlite", "file:outbox-install?mode=memory&cache=shared")
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	// A leftover table of the same name with other columns is refused.
	_, _ = db.ExecContext(ctx, "CREATE TABLE event_outbox (id TEXT PRIMARY KEY) STRICT")
	err := outbox.Install(ctx, db)
	fmt.Println(errors.Is(err, outbox.ErrSchemaMismatch))
	_, _ = db.ExecContext(ctx, "DROP TABLE event_outbox")

	fmt.Println(outbox.Install(ctx, db))
	fmt.Println(outbox.Verify(ctx, db))
	fmt.Println(outbox.Table("billing_outbox").Install(ctx, db))
	// Output:
	// true
	// <nil>
	// <nil>
	// <nil>
}

// KeepDead removes old published rows but leaves dead letters in the table
// for inspection.
func ExampleKeepDead() {
	ctx := context.Background()
	db, _ := sql.Open("sqlite", "file:outbox-keepdead?mode=memory&cache=shared")
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_ = outbox.Install(ctx, db)
	relay, _ := outbox.NewRelay(db, failing{}, outbox.WithMaxAttempts(1))
	_, _ = outbox.Enqueue(ctx, db, outbox.Message{ID: "m1", Subject: "s"})
	_, _, _ = relay.Once(ctx) // the only attempt fails: m1 is dead-lettered

	n, _ := relay.Purge(ctx, 0, outbox.KeepDead())
	st, _ := relay.Status(ctx)
	fmt.Println(n, st.Dead)
	// Output: 0 1
}

// ListDead pages through the messages that ran out of publish attempts, the
// most recently dead-lettered first.
func ExampleRelay_ListDead() {
	ctx := context.Background()
	db, _ := sql.Open("sqlite", "file:outbox-listdead?mode=memory&cache=shared")
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_ = outbox.Install(ctx, db)
	relay, _ := outbox.NewRelay(db, failing{}, outbox.WithMaxAttempts(1))
	_, _ = outbox.Enqueue(ctx, db, outbox.Message{ID: "m1", Subject: "orders.created"})
	_, _, _ = relay.Once(ctx) // the only attempt fails: m1 is dead-lettered

	opts := outbox.ListDeadOptions{Limit: 50}
	for {
		page, err := relay.ListDead(ctx, opts)
		if err != nil {
			fmt.Println(err)
			return
		}
		for i := range page.Messages {
			m := &page.Messages[i]
			fmt.Println(m.ID, m.Subject, m.Attempts, m.LastError)
		}
		if page.NextCursor == "" {
			break
		}
		opts.Cursor = page.NextCursor
	}
	// Output: m1 orders.created 1 broker down
}

// GiveUp lets an administrator drop the one message that holds the queue back,
// in the same transaction as the audit row that says who did it.
func ExampleRelay_GiveUp() {
	ctx := context.Background()
	db, _ := sql.Open("sqlite", "file:outbox-giveup?mode=memory&cache=shared")
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_ = outbox.Install(ctx, db)
	_, _ = db.ExecContext(ctx, "CREATE TABLE audit (who TEXT, what TEXT)")
	relay, _ := outbox.NewRelay(db, failing{})
	_, _ = outbox.Enqueue(ctx, db, outbox.Message{ID: "m1", Subject: "orders.created"})
	_, _, _ = relay.Once(ctx) // the destination refuses m1, which now backs off

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		panic(err)
	}
	defer func() { _ = tx.Rollback() }() // does nothing after Commit
	// ErrBeingSent: roll back and try again in a new transaction.
	if err := relay.GiveUp(ctx, tx, "m1", "unknown subject"); err != nil {
		fmt.Println(err)
		return
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO audit VALUES (?, ?)", "alice", "gave up m1"); err != nil {
		panic(err)
	}
	if err := tx.Commit(); err != nil {
		panic(err)
	}
	relay.Kick() // a sqlitedb transaction does this itself

	st, _ := relay.Status(ctx)
	page, _ := relay.ListDead(ctx, outbox.ListDeadOptions{})
	fmt.Println(st.Pending, st.Dead, st.GivenUp)
	fmt.Println(page.Messages[0].GivenUp, page.Messages[0].LastError)
	// Output:
	// 0 1 1
	// true given up: unknown subject; last publish error: broker down
}
