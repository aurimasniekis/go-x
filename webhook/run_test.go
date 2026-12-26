package webhook_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/webhook"
)

// run starts h.Run and returns a function that stops it and waits.
func run(t *testing.T, h *webhook.Hooks) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestRunRetries(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	h := f.open(t, local(), webhook.WithClock(clock.System()),
		webhook.WithBackoff(backoff.Policy{Base: time.Millisecond, Max: time.Millisecond}), webhook.WithMaxAttempts(1000000))
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	f.hooks = h
	f.endpoint(t, r.URL)
	stop := run(t, h)
	f.enqueue(t, webhook.Event{Type: "a"})
	<-r.got
	<-r.got
	stop()
}

func TestRunSlowReceiverDoesNotDelayAnother(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithConcurrency(4))
	slow, arrived := blocking(t)
	f.endpoint(t, slow, "slow")
	fast := newReceiver(t)
	f.endpoint(t, fast.URL, "fast")
	for range 10 {
		f.enqueue(t, webhook.Event{Type: "slow"})
	}
	stop := run(t, f.hooks)
	<-arrived
	<-arrived // the slow endpoint holds its two slots
	f.enqueue(t, webhook.Event{Type: "fast"})
	<-fast.got
	if len(arrived) != 0 {
		t.Error("the slow endpoint got more than half of the slots")
	}
	stop()
}

func TestRunShutdownKeepsTheAttempt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	url, arrived := blocking(t)
	f.endpoint(t, url)
	f.enqueue(t, webhook.Event{Type: "a"})
	stop := run(t, f.hooks)
	<-arrived
	stop()
	d := f.delivery(t)
	if d.State != webhook.StatePending || d.Attempts != 0 || d.LastError != "" {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestRunSleepsUntilDue(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithBackoff(backoff.Policy{Base: 30 * time.Second}))
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	<-r.got
	stop := run(t, f.hooks)
	// Run arms one timer, takes the wake left by Enqueue and arms another.
	if err := f.clock.AwaitWaiters(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(30 * time.Second)
	<-r.got
	stop()
}

func TestDisabledEndpointPauses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	e, _ := f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	yes, no := true, false
	off, err := f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, webhook.EndpointUpdate{Disabled: &yes}, e.Version)
	if err != nil || off.DisabledAt.IsZero() {
		t.Fatal(off, err)
	}
	f.drain(t, 0)
	stop := run(t, f.hooks)
	on, err := f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, webhook.EndpointUpdate{Disabled: &no}, off.Version)
	if err != nil || !on.DisabledAt.IsZero() {
		t.Fatal(on, err)
	}
	<-r.got
	stop()
}
