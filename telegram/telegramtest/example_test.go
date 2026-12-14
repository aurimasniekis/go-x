package telegramtest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/telegramtest"
)

// Start a fake Bot API server, point a client at it and read back what the
// bot sent.
func ExampleNew() {
	t := &exampleT{} // in a test, use the *testing.T you already have
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))

	_, err := client.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: 7, Text: "hello"})
	fmt.Println(err)
	msgs := srv.Messages(7)
	for i := range msgs {
		fmt.Println(msgs[i].MessageID, msgs[i].Text)
	}
	// Output:
	// <nil>
	// 1 hello
}

// The fake enforces the documented limits: a message over 4096 UTF-16 code
// units is refused with a 400 that is permanent, so retrying is pointless.
func ExampleServer_Calls() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))

	_, err := client.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: 7, Text: strings.Repeat("a", 4097)})
	fmt.Println(telegram.IsPermanent(err))
	calls := srv.Calls("sendMessage")
	for i := range calls {
		fmt.Println(calls[i].Method, calls[i].Status)
	}
	// Output:
	// true
	// sendMessage 400
}

// Rate limits read the clock given to WithClock, so a test advances time
// instead of sleeping: the fourth message in a second gets a 429 whose
// retry_after says how long to wait.
func ExampleWithClock() {
	t := &exampleT{}
	defer t.finish()

	now := time.Unix(1_700_000_000, 0)
	srv := telegramtest.New(t, telegramtest.WithClock(func() time.Time { return now }))
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))

	send := func() error {
		_, err := client.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: 7, Text: "x"})
		return err
	}
	for range 3 {
		_ = send()
	}
	err := send()
	wait, _ := telegram.RetryAfter(err)
	fmt.Println("limited:", wait)

	now = now.Add(wait)
	fmt.Println("after waiting:", send())
	// Output:
	// limited: 1s
	// after waiting: <nil>
}

// FailNext queues a failure for the next call of a method: here a 429 that
// asks the bot to wait 30 seconds.
func ExampleServer_FailNext() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))

	srv.FailNext("sendMessage", http.StatusTooManyRequests, "Too Many Requests: retry after 30", 30)
	_, err := client.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: 7, Text: "x"})
	wait, ok := telegram.RetryAfter(err)
	fmt.Println(wait, ok)
	// Output: 30s true
}

// Deliver posts an update to a webhook with the secret token the bot
// registered, the way Telegram does. WithWebhookTarget points deliveries at
// a local handler while the registered URL stays a realistic https one.
func ExampleServer_Deliver() {
	t := &exampleT{}
	defer t.finish()

	const secret = "my-secret-token"
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Println("secret ok:", telegram.CheckSecretToken(r, secret))
	}))
	defer handler.Close()

	srv := telegramtest.New(t, telegramtest.WithWebhookTarget(handler.URL))
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
	_ = client.SetWebhook(context.Background(), &telegram.SetWebhookParams{URL: "https://bot.example.com/hook", SecretToken: secret})

	status, err := srv.Deliver(context.Background(), telegram.Update{Message: &telegram.Message{Text: "hi"}})
	fmt.Println(status, err)
	// Output:
	// secret ok: true
	// 200 <nil>
}

// PushUpdate queues updates for getUpdates, which confirms them with the
// next offset.
func ExampleServer_PushUpdate() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))

	srv.PushUpdate(telegram.Update{Message: &telegram.Message{Text: "first"}})
	srv.PushUpdate(telegram.Update{Message: &telegram.Message{Text: "second"}})

	updates, _ := client.GetUpdates(context.Background(), telegram.GetUpdatesParams{})
	for _, u := range updates {
		fmt.Println(u.UpdateID, u.Message.Text)
	}
	next := updates[len(updates)-1].UpdateID + 1
	updates, _ = client.GetUpdates(context.Background(), telegram.GetUpdatesParams{Offset: next})
	fmt.Println(len(updates), "left")
	// Output:
	// 1 first
	// 2 second
	// 0 left
}

// GoneTopics simulates a forum whose topics vanished: sends into a topic fail
// with an error telegram.IsTopicGone recognizes.
func ExampleServer_GoneTopics() {
	t := &exampleT{}
	defer t.finish()

	srv := telegramtest.New(t)
	client, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))

	topic, _ := client.CreateForumTopic(context.Background(), &telegram.CreateForumTopicParams{ChatID: -100, Name: "Builds"})
	srv.GoneTopics(-100)
	_, err := client.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: -100, MessageThreadID: topic.MessageThreadID, Text: "x"})
	fmt.Println(telegram.IsTopicGone(err))
	// Output: true
}

// exampleT is the part of testing.TB that New uses, for examples, which have
// no *testing.T. In a test, pass the *testing.T itself.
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
