package sendqueue_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/sendqueue"
	"github.com/aurimasniekis/go-x/telegram/telegramtest"
)

// example starts a fake Bot API server and a queue sending to it, and
// returns a function that stops the queue.
func example() (*telegramtest.Server, *sendqueue.Queue, func()) {
	t := &exampleT{} // in a test, use the *testing.T you already have
	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
	q, _ := sendqueue.New(client)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		_ = q.Run(ctx)

		close(done)
	}()

	return srv, q, func() {
		cancel()
		<-done
		t.finish()
	}
}

func say(chat int64, text string) sendqueue.SendFunc {
	return func(ctx context.Context, c *telegram.Client) error {
		_, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: chat, Text: text})

		return err
	}
}

// Create a queue, start it with Run and enqueue a message. Done reports the
// outcome once Telegram answered.
func ExampleNew() {
	srv, q, stop := example()
	defer stop()

	sent := make(chan error, 1)

	err := q.Enqueue(sendqueue.Message{
		ChatID:   7,
		Priority: sendqueue.Normal,
		Send:     say(7, "hello"),
		Done:     func(err error) { sent <- err },
	})
	fmt.Println("enqueued:", err)
	fmt.Println("sent:", <-sent)

	msgs := srv.Messages(7)
	for i := range msgs {
		fmt.Println(msgs[i].Text)
	}
	// Output:
	// enqueued: <nil>
	// sent: <nil>
	// hello
}

// A message with a Key replaces a queued message with the same chat and key:
// only the newest status update is sent, and the replaced message's Done
// gets ErrCoalesced. The queue is not running yet, so both are still queued.
func ExampleMessage_coalescing() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
	q, _ := sendqueue.New(client)

	replaced := make(chan error, 1)
	delivered := make(chan error, 1)

	_ = q.Enqueue(sendqueue.Message{
		ChatID: 7, Priority: sendqueue.Low, Key: "build-42", Send: say(7, "building 10%"),
		Done: func(err error) { replaced <- err },
	})
	_ = q.Enqueue(sendqueue.Message{
		ChatID: 7, Priority: sendqueue.Low, Key: "build-42", Send: say(7, "building 90%"),
		Done: func(err error) { delivered <- err },
	})

	fmt.Println("first:", errors.Is(<-replaced, sendqueue.ErrCoalesced))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		_ = q.Run(ctx)

		close(done)
	}()

	fmt.Println("second:", <-delivered)
	cancel()
	<-done

	msgs := srv.Messages(7)
	for i := range msgs {
		fmt.Println(msgs[i].Text)
	}
	// Output:
	// first: true
	// second: <nil>
	// building 90%
}

// A SendFunc that makes several calls calls Take before each call after the
// first, so the extra calls obey the same limits.
func ExampleTake() {
	srv, q, stop := example()
	defer stop()

	sent := make(chan error, 1)

	_ = q.Enqueue(sendqueue.Message{
		ChatID:   7,
		Priority: sendqueue.Normal,
		Send: func(ctx context.Context, c *telegram.Client) error {
			for i, part := range []string{"part 1", "part 2"} {
				if i > 0 {
					if err := sendqueue.Take(ctx); err != nil {
						return err
					}
				}

				if err := say(7, part)(ctx, c); err != nil {
					return err
				}
			}

			return nil
		},
		Done: func(err error) { sent <- err },
	})
	fmt.Println(<-sent)

	msgs := srv.Messages(7)
	for i := range msgs {
		fmt.Println(msgs[i].Text)
	}
	// Output:
	// <nil>
	// part 1
	// part 2
}

// When a chat blocks the bot, its queue is dropped, WithOnBlocked is called
// once and Enqueue refuses the chat until SetBlocked clears it.
func ExampleQueue_SetBlocked() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
	blocked := make(chan int64, 1)
	q, _ := sendqueue.New(client, sendqueue.WithOnBlocked(func(chat int64) { blocked <- chat }))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		_ = q.Run(ctx)

		close(done)
	}()

	srv.Block(7)

	result := make(chan error, 1)
	_ = q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Normal, Send: say(7, "hi"), Done: func(err error) { result <- err }})

	fmt.Println("blocked chat:", <-blocked)
	fmt.Println("done is ErrBlocked:", errors.Is(<-result, sendqueue.ErrBlocked))

	err := q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Normal, Send: say(7, "again")})
	fmt.Println("enqueue:", errors.Is(err, sendqueue.ErrBlocked))

	srv.Unblock(7)
	q.SetBlocked(7, false)
	fmt.Println("after unblock:", q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Normal, Send: say(7, "again")}))

	cancel()
	<-done
	// Output:
	// blocked chat: 7
	// done is ErrBlocked: true
	// enqueue: true
	// after unblock: <nil>
}

// WithObserver reports what the queue does, for metrics.
func ExampleWithObserver() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
	events := make(chan sendqueue.Event, 8)
	q, _ := sendqueue.New(client, sendqueue.WithObserver(func(e sendqueue.Event) { events <- e }))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		_ = q.Run(ctx)

		close(done)
	}()

	_ = q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Urgent, Send: say(7, "hi")})

	var kinds []string
	for len(kinds) < 2 {
		kinds = append(kinds, (<-events).Kind.String())
	}

	slices.Sort(kinds)
	fmt.Println(kinds)

	cancel()
	<-done
	// Output: [queue_wait sent]
}

// exampleT is the part of testing.TB that telegramtest.New uses, for
// examples, which have no *testing.T. In a test, pass the *testing.T itself.
type exampleT struct {
	testing.TB
	cleanups []func()
}

func (t *exampleT) Helper() {}

func (t *exampleT) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }

func (t *exampleT) finish() {
	for _, f := range slices.Backward(t.cleanups) {
		f()
	}
}
