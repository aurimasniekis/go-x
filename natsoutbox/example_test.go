package natsoutbox_test

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/natsoutbox/natsoutboxtest"
	"github.com/aurimasniekis/go-x/outbox"
)

// Publish an outbox message. An application passes Connect, NewFromConn or a
// jetstream.JetStream here instead of the fake, and hands the publisher to
// outbox.NewRelay.
func Example() {
	js := &natsoutboxtest.JetStream{}
	subject, err := natsoutbox.EventSubject("shop")
	if err != nil {
		fmt.Println(err)
		return
	}
	publisher, err := natsoutbox.New(js,
		natsoutbox.WithSubject(subject),
		natsoutbox.WithStream(natsoutboxtest.DefaultStream),
		natsoutbox.WithAckHook(func(_ context.Context, m outbox.Message, ack jetstream.PubAck) {
			fmt.Println(m.ID, "stored, duplicate:", ack.Duplicate)
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	m := outbox.Message{ID: "evt_1", Type: "shop.order.created.v1", Subject: "42"}
	for range 2 { // the relay may publish a message again
		if err := publisher.Publish(context.Background(), m); err != nil {
			fmt.Println(err)
		}
	}
	fmt.Println(js.Messages()[0].Subject, len(js.Messages()))
	// Output:
	// evt_1 stored, duplicate: false
	// evt_1 stored, duplicate: true
	// evt.shop.order.created.42 1
}

// Tell failures worth retrying from those that are not.
func ExampleIsPermanent() {
	js := &natsoutboxtest.JetStream{}
	js.FailNext(jetstream.ErrNoStreamResponse)
	publisher, err := natsoutbox.New(js)
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	for _, subject := range []string{"orders.created", "orders..created"} {
		err := publisher.Publish(ctx, outbox.Message{ID: "evt_1", Subject: subject})
		fmt.Println(natsoutbox.IsPermanent(err), err)
	}
	// Output:
	// false natsoutbox: publish to "orders.created": nats: no response from stream
	// true natsoutbox: publish to "orders..created": natsoutbox: invalid subject: "orders..created" has an empty token
}

// Map messages to subjects with a function of your own.
func ExampleWithSubject() {
	js := &natsoutboxtest.JetStream{}
	publisher, err := natsoutbox.New(js, natsoutbox.WithSubject(func(m outbox.Message) (string, error) {
		return "tenant." + natsoutbox.SanitizeToken(m.Headers["Tenant"]) + "." + m.Subject, nil
	}))
	if err != nil {
		fmt.Println(err)
		return
	}
	m := outbox.Message{ID: "evt_1", Subject: "orders.created", Headers: map[string]string{"Tenant": "acme.eu"}}
	if err := publisher.Publish(context.Background(), m); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(js.Messages()[0].Subject)
	// Output: tenant.acme_eu.orders.created
}

// Build the subjects of an event bus.
func ExampleEventSubject() {
	subject, err := natsoutbox.EventSubject("shop")
	if err != nil {
		fmt.Println(err)
		return
	}
	s, err := subject(outbox.Message{Type: "order.created", Subject: "eu.order 42"})
	fmt.Println(s, err)
	// Output: evt.shop.order.created.eu.order_42 <nil>
}

func ExampleValidateSubject() {
	fmt.Println(natsoutbox.ValidateSubject("orders.created"))
	fmt.Println(natsoutbox.ValidateSubject("orders.*"))
	// Output:
	// <nil>
	// natsoutbox: invalid subject: "orders.*" has a wildcard token
}

// Relay a SQLite outbox to a NATS JetStream server. It needs a server, so it
// is compiled but not run.
func ExampleConnect() { //nolint:testableexamples // needs a NATS server
	ctx := context.Background()
	var db *sql.DB // the application's database, with outbox.Install done

	publisher, err := natsoutbox.Connect(ctx, "tls://nats.example.com:4222",
		natsoutbox.WithCredsFile("app.creds"),
		natsoutbox.WithStream("EVENTS"),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer publisher.Close()

	relay, err := outbox.NewRelay(db, publisher)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(relay.Run(ctx)) // returns when ctx ends
}
