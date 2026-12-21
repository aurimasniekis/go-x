package changefeed_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/clock"
)

func TestPollEveryWithBusWakeUps(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fake := clock.NewFake(time.UnixMilli(1_000_000))
	const every = 5 * time.Second
	s := connect(t, e.handler(changefeed.WithStreamClock(fake), changefeed.WithHeartbeat(0),
		changefeed.WithPollEvery(every)), "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v, want position", f)
	}
	// The stream starts one timer per loop iteration, so the waiter count
	// tells how far it got.
	await := func(n int) {
		t.Helper()
		if err := fake.AwaitWaiters(t.Context(), n); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(id string) {
		t.Helper()
		_, err := e.db.Write().ExecContext(t.Context(),
			"INSERT INTO changes (at, type, id, action) VALUES (1, 'doc', ?, 'created')", id)
		if err != nil {
			t.Fatal(err)
		}
	}
	want := func(seq int, id string) {
		t.Helper()
		f := s.nextEvent()
		if f.Event != "change" || f.ID != strconv.Itoa(seq) || !strings.Contains(f.Data, `"id":"`+id+`"`) {
			t.Fatalf("got %+v, want change %d (%s)", f, seq, id)
		}
	}

	// Only the poll can deliver this one.
	await(1)
	insert("a")
	fake.Advance(every)
	want(1, "a")

	// A wake-up delivers an earlier foreign row first, then its own.
	await(1)
	insert("b")
	e.record(t, ch("c"))
	want(2, "b")
	want(3, "c")

	// The next poll finds nothing new: a repeated row would show up before
	// "d". A new timer proves that the poll ran.
	await(2)
	fake.Advance(every)
	await(1)
	e.record(t, ch("d"))
	want(4, "d")
}

func TestPollEveryStops(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fake := clock.NewFake(time.UnixMilli(0))
	h := e.handler(changefeed.WithStreamClock(fake), changefeed.WithHeartbeat(0),
		changefeed.WithPollEvery(time.Second))
	returned := make(chan struct{})
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		h.ServeHTTP(w, r)
	}), "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v, want position", f)
	}
	if err := fake.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	// The client goes away while a poll timer is pending.
	if err := s.resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-returned:
	case <-t.Context().Done():
		t.Fatal("handler did not return")
	}
}
