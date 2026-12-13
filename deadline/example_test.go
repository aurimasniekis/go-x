package deadline_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/deadline"
)

// A Loop sleeps until the earliest deadline of its tasks and runs the ones
// that are due. Here one task expires something an hour from now. The fake
// clock stands in for time; production code leaves Loop.Clock nil.
func ExampleLoop() {
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	expiresAt := clk.Now().Add(time.Hour)
	expired := make(chan struct{})

	task := deadline.Task{
		Name: "expire",
		// Next reports when there is work; the zero time means none.
		Next: func(context.Context) (time.Time, error) {
			if expiresAt.IsZero() {
				return time.Time{}, nil
			}

			return expiresAt, nil
		},
		// Due does what is due now and says how many items it handled.
		Due: func(context.Context) (int, error) {
			if clk.Now().Before(expiresAt) {
				return 0, nil
			}

			fmt.Println("expired at", clk.Now().Format(time.TimeOnly))

			expiresAt = time.Time{}

			close(expired)

			return 1, nil
		},
	}

	loop := &deadline.Loop{Clock: clk}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- loop.Run(ctx, task) }()

	// Wait until the loop sleeps on its timer, then let the hour pass.
	_ = clk.AwaitWaiters(ctx, 1)
	clk.Advance(time.Hour)
	<-expired

	cancel()
	fmt.Println(errors.Is(<-done, context.Canceled))
	// Output:
	// expired at 01:00:00
	// true
}

// A Kicker wakes a consumer without ever blocking the producer. Kicks that
// arrive before the consumer looks coalesce into one wake-up, and keys say
// what changed.
func ExampleKicker() {
	var k deadline.Kicker

	k.Kick("alpha")
	k.Kick("beta", "alpha")
	k.Kick()

	<-k.C() // one wake-up for three kicks
	fmt.Println(k.Take())
	fmt.Println(k.Take() == nil)
	// Output:
	// [alpha beta]
	// true
}
