package sendqueue_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/sendqueue"
	"github.com/aurimasniekis/go-x/telegram/telegramtest"
)

// env is a queue on a fake clock in front of a telegramtest server that reads
// the same clock, so a send that breaks Telegram's limits gets a real 429.
type env struct {
	t   *testing.T
	fk  *clock.Fake
	tc  *tclock
	srv *telegramtest.Server
	cl  *telegram.Client
	q   *sendqueue.Queue

	mu      sync.Mutex
	results []result
	got     chan result
	ping    chan struct{}
	events  []sendqueue.Event
	stop    context.CancelFunc
	runDone chan error
}

type result struct {
	id  string
	err error
}

func newEnv(t *testing.T, opts ...sendqueue.Option) *env {
	t.Helper()

	e := &env{t: t, fk: clock.NewFake(time.Unix(1_700_000_000, 0)), got: make(chan result, 1024), ping: make(chan struct{}, 1)}
	e.tc = &tclock{Fake: e.fk, note: make(chan struct{}, 1)}
	e.srv = telegramtest.New(t, telegramtest.WithClock(e.fk.Now))

	cl, err := telegram.New(e.srv.Token(), telegram.WithBaseURL(e.srv.URL()))
	if err != nil {
		t.Fatalf("telegram.New: %v", err)
	}

	e.cl = cl
	all := append([]sendqueue.Option{
		sendqueue.WithClock(e.tc),
		sendqueue.WithObserver(func(ev sendqueue.Event) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.events = append(e.events, ev)

			select {
			case e.ping <- struct{}{}:
			default:
			}
		}),
	}, opts...)

	e.q, err = sendqueue.New(cl, all...)
	if err != nil {
		t.Fatalf("sendqueue.New: %v", err)
	}

	return e
}

// start runs the queue until the test ends or stopQueue is called.
func (e *env) start() {
	e.t.Helper()

	ctx, cancel := context.WithCancel(e.t.Context())
	e.stop = cancel
	e.runDone = make(chan error, 1)

	go func() { e.runDone <- e.q.Run(ctx) }()

	e.t.Cleanup(func() {
		cancel()

		if e.runDone != nil {
			<-e.runDone //nolint:errcheck // a channel receive; Run's result is read by stopQueue
		}
	})
}

// stopQueue stops the queue and returns Run's result.
func (e *env) stopQueue() error {
	e.t.Helper()
	e.stop()

	err := <-e.runDone
	e.runDone = nil

	return err
}

// text is a SendFunc that sends a plain message.
func text(chat int64, s string) sendqueue.SendFunc {
	return func(ctx context.Context, c *telegram.Client) error {
		_, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: chat, Text: s})

		return err
	}
}

// add enqueues a text message whose Done is collected.
func (e *env) add(chat int64, p sendqueue.Priority, key, s string) {
	e.t.Helper()
	e.addFunc(chat, p, key, s, text(chat, s))
}

func (e *env) addFunc(chat int64, p sendqueue.Priority, key, id string, f sendqueue.SendFunc) {
	e.t.Helper()

	err := e.q.Enqueue(sendqueue.Message{
		ChatID: chat, Priority: p, Key: key, Send: f,
		Done: func(err error) {
			r := result{id: id, err: err}
			e.mu.Lock()
			e.results = append(e.results, r)
			e.mu.Unlock()
			e.got <- r
		},
	})
	if err != nil {
		e.t.Fatalf("Enqueue(%s): %v", id, err)
	}
}

// wait collects n results. Whenever the queue starts waiting on a timer, it
// moves the fake clock to the earliest deadline the queue asked for, so time
// passes only as fast as the queue needs it to; the server's rate limits read
// the same clock, so no real time passes and a send that came too early is
// refused with a 429.
func (e *env) wait(n int) []result {
	e.t.Helper()

	var out []result

	var again <-chan struct{}

	for len(out) < n {
		select {
		case r := <-e.got:
			out = append(out, r)
		case <-e.tc.note:
			again = e.tc.advanceAgain()
		case <-again:
			again = e.tc.advanceAgain()
		case <-e.t.Context().Done():
			e.t.Fatalf("test ended after %d of %d results", len(out), n)
		}
	}

	return out
}

// until waits for cond, moving the clock like wait does. The queue's events
// wake it to check cond again.
func (e *env) until(cond func() bool) {
	e.t.Helper()

	var again <-chan struct{}

	for !cond() {
		select {
		case <-e.ping:
		case <-e.tc.note:
			again = e.tc.advanceAgain()
		case <-again:
			again = e.tc.advanceAgain()
		case <-e.t.Context().Done():
			e.t.Fatal("test ended before the condition held")
		}
	}
}

func (e *env) eventsOf(k sendqueue.EventKind) []sendqueue.Event {
	e.mu.Lock()
	defer e.mu.Unlock()

	var out []sendqueue.Event

	for _, ev := range e.events {
		if ev.Kind == k {
			out = append(out, ev)
		}
	}

	return out
}

// sent returns the texts of the messages the server holds for a chat.
func (e *env) sent(chat int64) []string {
	var out []string
	msgs := e.srv.Messages(chat)
	for i := range msgs {
		out = append(out, msgs[i].Text)
	}

	return out
}

// noRateLimits fails the test if the server refused any call with 429.
func (e *env) noRateLimits() {
	e.t.Helper()

	for _, c := range e.srv.Calls() {
		if c.Status == 429 {
			e.t.Fatalf("server rate limited a %s call at %v", c.Method, c.At)
		}
	}
}

// tclock is a fake clock that remembers the deadlines of the timers asked for
// and tells the test when a new one appears.
type tclock struct {
	*clock.Fake
	note chan struct{}

	mu sync.Mutex
	dl []time.Time
}

func (c *tclock) After(d time.Duration) <-chan time.Time {
	if d <= 0 {
		return c.Fake.After(d)
	}

	// Under the lock advance takes, so the deadline recorded is the one the
	// fake's timer gets.
	c.mu.Lock()
	c.dl = append(c.dl, c.Now().Add(d))
	ch := c.Fake.After(d)
	c.mu.Unlock()

	select {
	case c.note <- struct{}{}:
	default:
	}

	return ch
}

// advanceAgain advances the clock and returns a channel that is ready while
// there may be more deadlines to reach, or nil.
func (c *tclock) advanceAgain() <-chan struct{} {
	if !c.advance() {
		return nil
	}

	ch := make(chan struct{})
	close(ch)

	return ch
}

// advance moves the clock to the earliest deadline still ahead of it and
// forgets the ones behind it. It reports whether it moved.
func (c *tclock) advance() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.Now()
	c.dl = slices.DeleteFunc(c.dl, func(t time.Time) bool { return !t.After(now) })

	if len(c.dl) == 0 {
		return false
	}

	c.Set(slices.MinFunc(c.dl, time.Time.Compare))

	return true
}
