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
	if _, err := db.ExecContext(ctx, outbox.Schema); err != nil {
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
	_, _ = db.ExecContext(ctx, outbox.Schema)
	relay, _ := outbox.NewRelay(db, failing{})
	_, _ = outbox.Enqueue(ctx, db, outbox.Message{ID: "m1", Subject: "s"})
	_, failed, _ := relay.Once(ctx)
	st, _ := relay.Status(ctx)
	fmt.Println(failed, st.Pending, st.Retrying, st.LastError)
	// Output: 1 1 1 broker down
}

type failing struct{}

func (failing) Publish(context.Context, outbox.Message) error { return errors.New("broker down") }
