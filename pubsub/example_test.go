package pubsub_test

import (
	"fmt"

	"github.com/aurimasniekis/go-x/pubsub"
)

// A slow subscriber loses events instead of slowing the publisher down.
func ExampleBus() {
	bus := pubsub.New[string]()
	sub := bus.Subscribe(1, "jobs")
	defer sub.Close()

	bus.Publish("jobs", "first")
	bus.Publish("jobs", "second") // queue full: dropped
	bus.Publish("other", "ignored")

	fmt.Println(<-sub.C(), sub.Dropped())
	// Output: first 1
}

// WithObserver reports every delivery attempt, for metrics.
func ExampleWithObserver() {
	bus := pubsub.New[int](pubsub.WithObserver(func(topic string, dropped bool) {
		fmt.Println(topic, dropped)
	}))
	sub := bus.Subscribe(0)
	defer sub.Close()
	bus.Publish("t", 1)
	// Output: t true
}
