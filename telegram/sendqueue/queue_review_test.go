package sendqueue_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/sendqueue"
)

func noop(context.Context, *telegram.Client) error { return nil }

func TestNoticesAreBounded(t *testing.T) {
	t.Parallel()

	limits := sendqueue.DefaultLimits()
	limits.QueuePerChat = 1
	limits.QueueTotal = 2

	e := newEnv(t, sendqueue.WithLimits(limits))

	for chat := int64(1); chat <= 500; chat++ {
		_ = e.q.Enqueue(sendqueue.Message{ChatID: chat, Priority: sendqueue.Bulk, Send: noop})
	}

	// Messages are bounded by QueueTotal and notices by the same bound.
	if got, limit := e.q.Len(), 2*limits.QueueTotal; got > limit {
		t.Fatalf("Len = %d, want at most %d", got, limit)
	}

	if got := len(e.eventsOf(sendqueue.EventOverflowNotice)); got > limits.QueueTotal {
		t.Errorf("%d notices queued, want at most %d", got, limits.QueueTotal)
	}
}

func TestRefusedMessageGetsNoNotice(t *testing.T) {
	t.Parallel()

	limits := sendqueue.DefaultLimits()
	limits.QueuePerChat = 1
	limits.QueueTotal = 1

	e := newEnv(t, sendqueue.WithLimits(limits))
	e.add(1, sendqueue.Urgent, "", "u")

	err := e.q.Enqueue(sendqueue.Message{ChatID: 2, Priority: sendqueue.Bulk, Send: noop})
	if !errors.Is(err, sendqueue.ErrQueueFull) {
		t.Fatalf("Enqueue = %v, want ErrQueueFull", err)
	}

	if got := e.q.Len(); got != 1 {
		t.Errorf("Len = %d, want 1: a refused message must not queue a notice", got)
	}

	if n := len(e.eventsOf(sendqueue.EventOverflowNotice)); n != 0 {
		t.Errorf("%d notice events, want 0", n)
	}
}

func TestGlobalPauseIsCapped(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	start := e.fk.Now()

	var tries atomic.Int32

	e.addFunc(0, sendqueue.Normal, "", "g", func(context.Context, *telegram.Client) error {
		if tries.Add(1) == 1 {
			return &telegram.Error{Method: "getMe", Code: 429, Description: "Too Many Requests", RetryAfter: 1_000_000 * time.Second}
		}

		return nil
	})
	e.start()

	if r := e.wait(1)[0]; r.err != nil {
		t.Fatalf("Done = %v", r.err)
	}

	ev := e.eventsOf(sendqueue.EventRateLimited)
	if len(ev) != 1 || !ev[0].Global || ev[0].Wait != sendqueue.MaxGlobalPause {
		t.Fatalf("rate limited events = %+v, want one global pause of %v", ev, sendqueue.MaxGlobalPause)
	}

	if d := e.fk.Now().Sub(start); d > sendqueue.MaxGlobalPause+time.Minute {
		t.Errorf("clock advanced %v, want about %v", d, sendqueue.MaxGlobalPause)
	}
}

func TestEnqueueRacesShutdown(t *testing.T) {
	t.Parallel()

	for round := range 20 {
		t.Run(fmt.Sprintf("round%d", round), func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			e.start()

			var accepted, done atomic.Int64

			var wg sync.WaitGroup

			for g := range 8 {
				wg.Go(func() {
					for i := range 50 {
						err := e.q.Enqueue(sendqueue.Message{
							ChatID:   int64(g%4 + 1),
							Priority: sendqueue.Priority(1 + i%5),
							Key:      fmt.Sprintf("k%d", i%3),
							Send:     noop,
							Done:     func(error) { done.Add(1) },
						})

						switch {
						case err == nil:
							accepted.Add(1)
						case !errors.Is(err, sendqueue.ErrClosed):
							t.Errorf("Enqueue = %v", err)
						}
					}
				})
			}

			if err := e.stopQueue(); err != nil {
				t.Errorf("Run = %v", err)
			}

			wg.Wait()

			if a, d := accepted.Load(), done.Load(); a != d {
				t.Errorf("%d messages accepted, %d Done calls", a, d)
			}
		})
	}
}
