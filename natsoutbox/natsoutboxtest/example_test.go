package natsoutboxtest_test

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/natsoutbox/natsoutboxtest"
	"github.com/aurimasniekis/go-x/outbox"
)

// Test how code behaves through an outage and a lost acknowledgement.
func Example() {
	js := &natsoutboxtest.JetStream{}
	publisher, err := natsoutbox.New(js)
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	m := outbox.Message{ID: "evt_1", Subject: "orders.created"}

	js.SetError(jetstream.ErrNoStreamResponse)
	fmt.Println(publisher.Publish(ctx, m) != nil, len(js.Messages()))

	js.SetError(nil)
	js.LoseAcks(1)
	fmt.Println(publisher.Publish(ctx, m) != nil, len(js.Messages()))

	fmt.Println(publisher.Publish(ctx, m) != nil, len(js.Messages()))
	// Output:
	// true 0
	// true 1
	// false 1
}
