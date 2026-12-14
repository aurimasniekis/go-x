package sendqueue_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/sendqueue"
)

func ids(rs []result) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.id)
	}

	return out
}

func TestRespectsServerBuckets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		chats []int64
		per   int
		min   time.Duration // least fake time the sends must take
	}{
		{"one private chat", []int64{7}, 12, 9 * time.Second},
		{"two private chats", []int64{7, 8}, 8, 5 * time.Second},
		{"one group", []int64{-100}, 30, 30 * time.Second},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			start := e.fk.Now()
			want := map[int64][]string{}

			for i := range tc.per {
				for _, c := range tc.chats {
					s := fmt.Sprintf("m%d", i)
					want[c] = append(want[c], s)
					e.add(c, sendqueue.Normal, "", s)
				}
			}

			e.start()

			for _, r := range e.wait(tc.per * len(tc.chats)) {
				if r.err != nil {
					t.Fatalf("Done(%s) = %v", r.id, r.err)
				}
			}

			e.noRateLimits()

			for c, w := range want {
				if got := e.sent(c); !slices.Equal(got, w) {
					t.Errorf("chat %d got %v, want %v (per-chat order)", c, got, w)
				}
			}

			if el := e.fk.Now().Sub(start); el < tc.min {
				t.Errorf("sends took %v of fake time, want at least %v", el, tc.min)
			}
		})
	}
}

func TestPriorityOrder(t *testing.T) {
	t.Parallel()

	e := newEnv(t, sendqueue.WithWorkers(1))

	// Different chats, so only the priority and the enqueue order decide.
	e.add(1, sendqueue.Bulk, "", "bulk")
	e.add(2, sendqueue.Low, "", "low")
	e.add(3, sendqueue.Normal, "", "normal")
	e.add(4, sendqueue.Urgent, "", "urgent")
	e.add(5, sendqueue.Interactive, "", "interactive")
	e.add(6, sendqueue.Interactive, "", "interactive2")

	if got := e.q.Len(); got != 6 {
		t.Fatalf("Len = %d, want 6", got)
	}

	if got := e.q.Depth(sendqueue.Urgent); got != 1 {
		t.Fatalf("Depth(Urgent) = %d, want 1", got)
	}

	if got := e.q.Depth(0); got != 0 {
		t.Fatalf("Depth(0) = %d, want 0", got)
	}

	e.start()

	got := ids(e.wait(6))
	want := []string{"interactive", "interactive2", "urgent", "normal", "low", "bulk"}

	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestCoalescing(t *testing.T) {
	t.Parallel()

	t.Run("queued message is replaced", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		e.add(7, sendqueue.Low, "card", "v1")
		e.add(7, sendqueue.Low, "other", "other")
		e.add(7, sendqueue.Low, "card", "v2")
		e.add(8, sendqueue.Low, "card", "other chat") // another chat never coalesces
		e.add(7, sendqueue.Low, "card", "v3")

		e.start()

		rs := e.wait(5)
		errs := map[string]error{}

		for _, r := range rs {
			errs[r.id] = r.err
		}

		for _, id := range []string{"v1", "v2"} {
			if !errors.Is(errs[id], sendqueue.ErrCoalesced) {
				t.Errorf("Done(%s) = %v, want ErrCoalesced", id, errs[id])
			}
		}

		// The replacement keeps the place of the first message.
		if got, want := e.sent(7), []string{"v3", "other"}; !slices.Equal(got, want) {
			t.Errorf("chat 7 got %v, want %v", got, want)
		}

		if n := len(e.eventsOf(sendqueue.EventCoalesced)); n != 2 {
			t.Errorf("%d coalesced events, want 2", n)
		}
	})

	t.Run("message in flight is not replaced", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		started, release := make(chan struct{}), make(chan struct{})

		e.addFunc(7, sendqueue.Normal, "k", "first", func(ctx context.Context, c *telegram.Client) error {
			close(started)
			<-release

			return text(7, "first")(ctx, c)
		})
		e.start()
		<-started
		e.add(7, sendqueue.Normal, "k", "second")
		close(release)

		for _, r := range e.wait(2) {
			if r.err != nil {
				t.Errorf("Done(%s) = %v", r.id, r.err)
			}
		}

		if got, want := e.sent(7), []string{"first", "second"}; !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("a different priority moves it to the back of its class", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, sendqueue.WithWorkers(1))
		e.add(7, sendqueue.Low, "k", "old")
		e.add(8, sendqueue.Normal, "", "normal")
		e.add(7, sendqueue.Normal, "k", "new")
		e.start()

		got := ids(e.wait(3))
		if want := []string{"old", "normal", "new"}; !slices.Equal(got, want) {
			t.Errorf("order = %v, want %v", got, want)
		}
	})
}

func TestRateLimitPause(t *testing.T) {
	t.Parallel()

	limited := func(after time.Duration) error {
		return &telegram.Error{Method: "sendMessage", Code: 429, Description: "Too Many Requests", RetryAfter: after}
	}

	t.Run("one chat", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		start := e.fk.Now()
		var mu sync.Mutex
		var sentAt time.Time
		tries := 0

		e.addFunc(1, sendqueue.Normal, "", "a", func(ctx context.Context, c *telegram.Client) error {
			mu.Lock()
			tries++
			n := tries
			mu.Unlock()

			if n == 1 {
				return limited(5 * time.Second)
			}

			mu.Lock()
			sentAt = e.fk.Now()
			mu.Unlock()

			return text(1, "a")(ctx, c)
		})
		e.add(2, sendqueue.Normal, "", "b")
		e.start()

		// b is not held back by a's pause.
		if r := <-e.got; r.id != "b" || r.err != nil {
			t.Fatalf("first result = %+v, want b delivered", r)
		}

		if e.fk.Now() != start {
			t.Fatalf("clock moved before a's pause")
		}

		if r := e.wait(1)[0]; r.id != "a" || r.err != nil {
			t.Fatalf("result = %+v, want a delivered", r)
		}

		mu.Lock()
		defer mu.Unlock()

		if d := sentAt.Sub(start); d < 5*time.Second {
			t.Errorf("a retried after %v, want at least 5s", d)
		}

		ev := e.eventsOf(sendqueue.EventRateLimited)
		if len(ev) != 1 || ev[0].Global || ev[0].Wait != 5*time.Second || ev[0].ChatID != 1 {
			t.Errorf("rate limited events = %+v", ev)
		}
	})

	t.Run("global", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, sendqueue.WithWorkers(1))
		start := e.fk.Now()
		var mu sync.Mutex
		var cAt time.Time
		tries := map[string]int{}

		failFirst := func(id string, chat int64, after time.Duration) sendqueue.SendFunc {
			return func(ctx context.Context, c *telegram.Client) error {
				mu.Lock()
				tries[id]++
				n := tries[id]
				mu.Unlock()

				if n == 1 {
					return limited(after)
				}

				return text(chat, id)(ctx, c)
			}
		}

		e.addFunc(1, sendqueue.Urgent, "", "a", failFirst("a", 1, 2*time.Second))
		e.addFunc(2, sendqueue.Urgent, "", "b", failFirst("b", 2, 6*time.Second))
		e.addFunc(3, sendqueue.Normal, "", "c", func(ctx context.Context, c *telegram.Client) error {
			mu.Lock()
			cAt = e.fk.Now()
			mu.Unlock()

			return text(3, "c")(ctx, c)
		})
		e.start()

		for _, r := range e.wait(3) {
			if r.err != nil {
				t.Errorf("Done(%s) = %v", r.id, r.err)
			}
		}

		mu.Lock()
		defer mu.Unlock()

		// b's 429 came right after a's from another chat: every chat pauses.
		if d := cAt.Sub(start); d < 6*time.Second {
			t.Errorf("chat 3 sent after %v, want at least 6s (global pause)", d)
		}

		ev := e.eventsOf(sendqueue.EventRateLimited)
		if len(ev) != 2 || ev[0].Global || !ev[1].Global {
			t.Errorf("rate limited events = %+v, want chat then global", ev)
		}

		e.noRateLimits()
	})

	t.Run("answer from the server", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		e.srv.FailNext("sendMessage", 429, "Too Many Requests: retry after 3", 3)
		e.add(1, sendqueue.Normal, "", "a")
		e.start()

		if r := e.wait(1)[0]; r.err != nil {
			t.Fatalf("Done = %v", r.err)
		}

		if got := e.sent(1); !slices.Equal(got, []string{"a"}) {
			t.Errorf("got %v", got)
		}

		if ev := e.eventsOf(sendqueue.EventRateLimited); len(ev) != 1 || ev[0].Wait != 3*time.Second {
			t.Errorf("events = %+v", ev)
		}
	})

	t.Run("a call without a chat pauses every chat", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		n := 0

		e.addFunc(0, sendqueue.Interactive, "", "answer", func(context.Context, *telegram.Client) error {
			n++
			if n == 1 {
				return limited(0)
			}

			return nil
		})
		e.start()

		if r := e.wait(1)[0]; r.err != nil {
			t.Fatalf("Done = %v", r.err)
		}

		if ev := e.eventsOf(sendqueue.EventRateLimited); len(ev) != 1 || !ev[0].Global || ev[0].Wait != time.Second {
			t.Errorf("events = %+v, want one global pause of 1s", ev)
		}
	})
}

func TestRetries(t *testing.T) {
	t.Parallel()

	server := &telegram.Error{Method: "sendMessage", Code: 502, Description: "Bad Gateway"}
	transport := &telegram.TransportError{Err: errors.New("connection reset")}
	bad := &telegram.Error{Method: "sendMessage", Code: 400, Description: "Bad Request"}

	tests := []struct {
		name     string
		failures int
		err      error
		wantErr  bool
		attempts int
	}{
		{"5xx once", 1, server, false, 2},
		{"transport twice", 2, transport, false, 3},
		{"5xx three times", 3, server, false, 4},
		{"5xx for ever", 99, server, true, 4},
		{"permanent error", 99, bad, true, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			e := newEnv(t, sendqueue.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			attempts := 0

			e.addFunc(1, sendqueue.Normal, "", "a", func(ctx context.Context, c *telegram.Client) error {
				attempts++
				if attempts <= tc.failures {
					return tc.err
				}

				return text(1, "a")(ctx, c)
			})
			e.start()

			r := e.wait(1)[0]
			if (r.err != nil) != tc.wantErr {
				t.Fatalf("Done = %v, wantErr %v", r.err, tc.wantErr)
			}

			if tc.wantErr && !errors.Is(r.err, tc.err) {
				t.Errorf("Done = %v, want the send error", r.err)
			}

			if attempts != tc.attempts {
				t.Errorf("%d attempts, want %d", attempts, tc.attempts)
			}

			if tc.wantErr && !bytes.Contains(logs.Bytes(), []byte("telegram send failed")) {
				t.Errorf("no failure logged: %q", logs.String())
			}
		})
	}
}

func TestBlockedChat(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var blocked []int64

	e := newEnv(t, sendqueue.WithOnBlocked(func(id int64) {
		mu.Lock()
		defer mu.Unlock()
		blocked = append(blocked, id)
	}))
	e.srv.Block(7)
	e.add(7, sendqueue.Normal, "", "a")
	e.add(7, sendqueue.Normal, "", "b")
	e.add(7, sendqueue.Low, "", "c")
	e.add(8, sendqueue.Normal, "", "other")
	e.start()

	for _, r := range e.wait(4) {
		if r.id == "other" {
			if r.err != nil {
				t.Errorf("Done(other) = %v", r.err)
			}

			continue
		}

		if !errors.Is(r.err, sendqueue.ErrBlocked) {
			t.Errorf("Done(%s) = %v, want ErrBlocked", r.id, r.err)
		}
	}

	mu.Lock()
	if !slices.Equal(blocked, []int64{7}) {
		t.Errorf("OnBlocked calls = %v, want [7] once", blocked)
	}
	mu.Unlock()

	if !e.q.Blocked(7) || e.q.Blocked(8) {
		t.Errorf("Blocked(7) = %v, Blocked(8) = %v", e.q.Blocked(7), e.q.Blocked(8))
	}

	err := e.q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Normal, Send: text(7, "x")})
	if !errors.Is(err, sendqueue.ErrBlocked) {
		t.Errorf("Enqueue to blocked chat = %v, want ErrBlocked", err)
	}

	// The user wrote again.
	e.srv.Unblock(7)
	e.q.SetBlocked(7, false)
	e.add(7, sendqueue.Normal, "", "again")

	if r := e.wait(1)[0]; r.err != nil {
		t.Errorf("Done(again) = %v", r.err)
	}

	if len(e.eventsOf(sendqueue.EventBlocked)) != 1 {
		t.Errorf("events = %+v", e.eventsOf(sendqueue.EventBlocked))
	}
}

func TestSetBlockedDropsQueue(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.add(7, sendqueue.Normal, "k", "a")
	e.add(7, sendqueue.Low, "", "b")
	e.add(8, sendqueue.Normal, "", "c")
	e.q.SetBlocked(0, true) // ignored
	e.q.SetBlocked(7, true)

	rs := e.wait(2)[:2]
	for _, r := range rs {
		if !errors.Is(r.err, sendqueue.ErrBlocked) {
			t.Errorf("Done(%s) = %v, want ErrBlocked", r.id, r.err)
		}
	}

	if e.q.Len() != 1 {
		t.Errorf("Len = %d, want 1", e.q.Len())
	}

	// A chat blocked before it was ever used is refused too.
	e.q.SetBlocked(99, true)

	if err := e.q.Enqueue(sendqueue.Message{ChatID: 99, Priority: sendqueue.Normal, Send: text(99, "x")}); !errors.Is(err, sendqueue.ErrBlocked) {
		t.Errorf("Enqueue = %v, want ErrBlocked", err)
	}
}

func TestOverflow(t *testing.T) {
	t.Parallel()

	limits := sendqueue.DefaultLimits()
	limits.QueuePerChat = 2
	limits.QueueTotal = 3

	t.Run("per chat bound drops the oldest and sends one notice", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, sendqueue.WithLimits(limits))
		for i := range 5 {
			e.add(7, sendqueue.Normal, "", fmt.Sprintf("m%d", i))
		}

		// The first three were dropped to make room; one notice is queued.
		if got := e.q.Len(); got != 3 {
			t.Fatalf("Len = %d, want 2 messages and a notice", got)
		}

		e.start()

		rs := e.wait(5)
		e.until(func() bool { return len(e.sent(7)) == 3 })

		dropped := 0

		for _, r := range rs {
			if errors.Is(r.err, sendqueue.ErrQueueFull) {
				dropped++
			} else if r.err != nil {
				t.Errorf("Done(%s) = %v", r.id, r.err)
			}
		}

		if dropped != 3 {
			t.Errorf("%d messages dropped, want 3", dropped)
		}

		// Normal messages keep their order; the notice (also Normal) was
		// queued after the first drop and so comes before m3 and m4? It was
		// created when m0 was dropped, before m3 existed.
		got := e.sent(7)
		want := []string{"3 updates - open the app", "m3", "m4"}
		slices.Sort(got)
		slices.Sort(want)

		if !slices.Equal(got, want) {
			t.Errorf("chat got %v, want %v", got, want)
		}

		if n := len(e.eventsOf(sendqueue.EventOverflowNotice)); n != 1 {
			t.Errorf("%d notice events, want 1", n)
		}
	})

	t.Run("a less urgent message is refused", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, sendqueue.WithLimits(limits))
		e.add(7, sendqueue.Urgent, "", "u1")
		e.add(7, sendqueue.Urgent, "", "u2")

		err := e.q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Bulk, Send: text(7, "bulk")})
		if !errors.Is(err, sendqueue.ErrQueueFull) {
			t.Fatalf("Enqueue = %v, want ErrQueueFull", err)
		}

		if len(e.eventsOf(sendqueue.EventDroppedFull)) != 1 {
			t.Errorf("events = %+v", e.events)
		}

		e.start()
		e.wait(2)
		e.until(func() bool { return len(e.sent(7)) == 2 })

		if got := e.sent(7); len(got) != 2 {
			t.Errorf("chat got %v, want both messages and no notice for the refused one", got)
		}
	})

	t.Run("total bound", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, sendqueue.WithLimits(limits))
		e.add(1, sendqueue.Low, "", "a")
		e.add(2, sendqueue.Low, "", "b")
		e.add(3, sendqueue.Low, "", "c")
		e.add(4, sendqueue.Normal, "", "d") // drops a, the oldest of the least urgent

		if r := <-e.got; r.id != "a" || !errors.Is(r.err, sendqueue.ErrQueueFull) {
			t.Errorf("first result = %+v, want a dropped", r)
		}

		err := e.q.Enqueue(sendqueue.Message{ChatID: 5, Priority: sendqueue.Bulk, Send: text(5, "x")})
		if !errors.Is(err, sendqueue.ErrQueueFull) {
			t.Errorf("Enqueue = %v, want ErrQueueFull", err)
		}
	})

	t.Run("custom notice", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, sendqueue.WithLimits(limits), sendqueue.WithOverflow(func(chat int64, n int) sendqueue.SendFunc {
			return text(chat, fmt.Sprintf("lost %d", n))
		}))
		for i := range 3 {
			e.add(7, sendqueue.Normal, "", fmt.Sprintf("m%d", i))
		}

		e.start()
		e.wait(3)
		e.until(func() bool { return len(e.sent(7)) == 3 })

		if got := e.sent(7); !slices.Contains(got, "lost 1") {
			t.Errorf("chat got %v, want the custom notice", got)
		}
	})
}

func TestTake(t *testing.T) {
	t.Parallel()

	t.Run("a multi-call send stays within the limits", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		start := e.fk.Now()

		e.addFunc(7, sendqueue.Normal, "", "album", func(ctx context.Context, c *telegram.Client) error {
			for i := range 8 {
				if i > 0 {
					if err := sendqueue.Take(ctx); err != nil {
						return err
					}
				}

				if err := text(7, fmt.Sprintf("part%d", i))(ctx, c); err != nil {
					return err
				}
			}

			return nil
		})
		e.start()

		if r := e.wait(1)[0]; r.err != nil {
			t.Fatalf("Done = %v", r.err)
		}

		e.noRateLimits()

		if got := len(e.sent(7)); got != 8 {
			t.Errorf("%d parts sent, want 8", got)
		}

		if el := e.fk.Now().Sub(start); el < 5*time.Second {
			t.Errorf("took %v of fake time, want at least 5s (burst 3, then 1/s)", el)
		}
	})

	t.Run("outside a send function", func(t *testing.T) {
		t.Parallel()

		if err := sendqueue.Take(t.Context()); !errors.Is(err, sendqueue.ErrInvalidMessage) {
			t.Errorf("Take = %v, want ErrInvalidMessage", err)
		}
	})

	t.Run("respects the context", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		var takeErr error

		e.addFunc(7, sendqueue.Normal, "", "x", func(ctx context.Context, c *telegram.Client) error {
			inner, cancel := context.WithCancel(ctx)
			defer cancel()

			// Burst 3: two more takes are free, the third has to wait.
			for range 2 {
				if err := sendqueue.Take(inner); err != nil {
					return err
				}
			}

			go func() {
				_ = e.fk.AwaitWaiters(ctx, 1)
				cancel()
			}()

			takeErr = sendqueue.Take(inner)

			return nil
		})
		e.start()
		<-e.got

		if !errors.Is(takeErr, context.Canceled) {
			t.Errorf("Take = %v, want context.Canceled", takeErr)
		}
	})
}

func TestLifecycle(t *testing.T) {
	t.Parallel()

	t.Run("second Run", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		e.start()

		// Run has started once an Enqueue is served.
		e.add(7, sendqueue.Normal, "", "a")
		e.wait(1)

		if err := e.q.Run(t.Context()); !errors.Is(err, sendqueue.ErrRunning) {
			t.Errorf("second Run = %v, want ErrRunning", err)
		}
	})

	t.Run("shutdown drops the queue", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		e.add(7, sendqueue.Normal, "", "queued")
		e.add(8, sendqueue.Normal, "", "queued2")
		e.stop = func() {}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		if err := e.q.Run(ctx); err != nil {
			t.Fatalf("Run = %v", err)
		}

		for _, r := range e.wait(2) {
			if !errors.Is(r.err, sendqueue.ErrClosed) {
				t.Errorf("Done(%s) = %v, want ErrClosed", r.id, r.err)
			}
		}

		if err := e.q.Enqueue(sendqueue.Message{ChatID: 1, Priority: sendqueue.Normal, Send: text(1, "x")}); !errors.Is(err, sendqueue.ErrClosed) {
			t.Errorf("Enqueue after Run = %v, want ErrClosed", err)
		}

		if err := e.q.Run(t.Context()); !errors.Is(err, sendqueue.ErrClosed) {
			t.Errorf("Run after stop = %v, want ErrClosed", err)
		}

		if n := len(e.eventsOf(sendqueue.EventDroppedShutdown)); n != 2 {
			t.Errorf("%d shutdown events, want 2", n)
		}
	})

	t.Run("a call in flight is cut off", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t)
		started := make(chan struct{})

		e.addFunc(7, sendqueue.Normal, "", "slow", func(ctx context.Context, _ *telegram.Client) error {
			close(started)
			<-ctx.Done()

			return ctx.Err()
		})
		e.start()
		<-started

		if err := e.stopQueue(); err != nil {
			t.Fatalf("Run = %v", err)
		}

		r := <-e.got
		if !errors.Is(r.err, sendqueue.ErrClosed) || !errors.Is(r.err, context.Canceled) {
			t.Errorf("Done = %v, want ErrClosed wrapping context.Canceled", r.err)
		}
	})
}

func TestCallbacksRunOutsideTheLock(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	done := make(chan error, 1)

	// Done enqueues again, which takes the lock: it would deadlock if Done
	// ran under it. The same for a coalesced message's Done.
	err := e.q.Enqueue(sendqueue.Message{
		ChatID: 7, Priority: sendqueue.Normal, Key: "k", Send: text(7, "old"),
		Done: func(error) {
			done <- e.q.Enqueue(sendqueue.Message{ChatID: 7, Priority: sendqueue.Normal, Send: text(7, "from done")})
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	e.add(7, sendqueue.Normal, "k", "new")

	if err := <-done; err != nil {
		t.Fatalf("Enqueue from Done = %v", err)
	}

	e.start()
	e.wait(1)
	e.until(func() bool { return len(e.sent(7)) == 2 })

	if got, want := e.sent(7), []string{"new", "from done"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInteractiveReserve(t *testing.T) {
	t.Parallel()

	// 4 workers keep one slot for Interactive messages: three long sends fill
	// the others and an interactive one still goes out.
	e := newEnv(t, sendqueue.WithWorkers(4))
	hold := make(chan struct{})
	started := make(chan struct{}, 3)

	for i := range 4 {
		e.addFunc(int64(10+i), sendqueue.Bulk, "", fmt.Sprintf("long%d", i), func(context.Context, *telegram.Client) error {
			started <- struct{}{}
			<-hold

			return nil
		})
	}

	e.start()

	for range 3 {
		<-started
	}

	e.add(1, sendqueue.Interactive, "", "answer")

	if r := <-e.got; r.id != "answer" || r.err != nil {
		t.Fatalf("first result = %+v, want the interactive message", r)
	}

	close(hold)
	e.wait(4)
}

func TestSetLimits(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	if got := e.q.Limits(); got != sendqueue.DefaultLimits() {
		t.Errorf("Limits = %+v", got)
	}

	slow := sendqueue.DefaultLimits()
	slow.ChatBurst = 1
	slow.GroupPerMinute = 6
	slow.GlobalPerSecond = 5

	if err := e.q.SetLimits(slow); err != nil {
		t.Fatalf("SetLimits: %v", err)
	}

	if got := e.q.Limits(); got != slow {
		t.Errorf("Limits = %+v, want %+v", got, slow)
	}

	if err := e.q.SetLimits(sendqueue.Limits{}); !errors.Is(err, sendqueue.ErrInvalidOption) {
		t.Errorf("SetLimits(zero) = %v, want ErrInvalidOption", err)
	}

	if got := e.q.Limits(); got != slow {
		t.Errorf("an invalid SetLimits changed the limits: %+v", got)
	}

	// Burst 1: a second message to the chat must wait a full second.
	start := e.fk.Now()
	e.add(7, sendqueue.Normal, "", "a")
	e.add(7, sendqueue.Normal, "", "b")
	e.add(-5, sendqueue.Normal, "", "g1")
	e.add(-5, sendqueue.Normal, "", "g2")
	e.start()
	e.wait(4)
	e.noRateLimits()

	// Group: 6 a minute with burst 6, so both group messages go at once.
	if el := e.fk.Now().Sub(start); el < time.Second || el > 3*time.Second {
		t.Errorf("took %v, want about 1s", el)
	}
}

func TestIdleChatsAreForgotten(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.add(7, sendqueue.Normal, "", "a")
	e.start()
	e.wait(1)

	// After a quiet minute the sweep runs on the next wake-up.
	e.fk.Advance(2 * time.Minute)
	e.add(7, sendqueue.Normal, "", "b")
	e.wait(1)

	if got := e.sent(7); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("got %v", got)
	}
}

func TestEnqueueValidation(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	send := text(1, "x")

	tests := []struct {
		name string
		m    sendqueue.Message
	}{
		{"no send", sendqueue.Message{ChatID: 1, Priority: sendqueue.Normal}},
		{"zero priority", sendqueue.Message{ChatID: 1, Send: send}},
		{"priority too high", sendqueue.Message{ChatID: 1, Priority: sendqueue.Bulk + 1, Send: send}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := e.q.Enqueue(tc.m); !errors.Is(err, sendqueue.ErrInvalidMessage) {
				t.Errorf("Enqueue = %v, want ErrInvalidMessage", err)
			}
		})
	}
}

func TestChatKindChange(t *testing.T) {
	t.Parallel()

	// A chat first sent to as private and then flagged as a group moves to
	// the group bucket.
	e := newEnv(t)
	e.add(7, sendqueue.Normal, "", "a")

	if err := e.q.Enqueue(sendqueue.Message{ChatID: 7, Group: true, Priority: sendqueue.Normal, Send: text(7, "b")}); err != nil {
		t.Fatal(err)
	}

	e.start()
	e.wait(1)
	e.until(func() bool { return len(e.sent(7)) == 2 })
}

func TestConcurrentEnqueue(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.start()

	const chats, per = 6, 5

	var wg sync.WaitGroup

	for c := range chats {
		wg.Go(func() {
			for i := range per {
				e.add(int64(c+1), sendqueue.Priority(1+i%5), "", fmt.Sprintf("c%dm%d", c, i))
			}
		})
	}

	wg.Wait()

	for _, r := range e.wait(chats * per) {
		if r.err != nil {
			t.Errorf("Done(%s) = %v", r.id, r.err)
		}
	}

	e.noRateLimits()
	_ = e.q.Len()
	_ = e.q.Blocked(1)
}
