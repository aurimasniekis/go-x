package sse_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sse"
)

// Stream events from a handler: NewWriter sets the headers, Event frames
// each message and multi-line data becomes several data lines.
func Example() {
	h := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		w, err := sse.NewWriter(rw)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = w.Event("greeting", "1", "hello\nworld")
		_ = w.Event("count", "2", map[string]int{"n": 2})
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/events", nil))
	fmt.Println(rec.Header().Get("Content-Type"))
	fmt.Print(rec.Body.String())
	// Output:
	// text/event-stream
	// event: greeting
	// id: 1
	// data: hello
	// data: world
	//
	// event: count
	// id: 2
	// data: {"n":2}
	//
}

// LastEventID tells a reconnecting client's resume point.
func ExampleLastEventID() {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/events", nil)
	r.Header.Set("Last-Event-ID", "41")
	fmt.Println(sse.LastEventID(r))
	// Output: 41
}

// Heartbeat keeps an idle stream alive. A fake clock drives the timer here;
// production code uses the default system clock.
func ExampleWriter_Heartbeat() {
	fake := clock.NewFake(time.Unix(0, 0))
	rec := httptest.NewRecorder()
	w, _ := sse.NewWriter(rec, sse.WithClock(fake))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Heartbeat(ctx, 15*time.Second) }()
	_ = fake.AwaitWaiters(ctx, 1)
	fake.Advance(15 * time.Second)
	_ = fake.AwaitWaiters(ctx, 1) // the next timer is armed after the write
	cancel()
	if err := <-done; err != nil {
		fmt.Println(err)
	}
	fmt.Print(rec.Body.String())
	// Output:
	// : heartbeat
	//
}

// A Guard re-checks authorization on a signal and ends the stream with a
// final "end" event when the check fails.
func ExampleGuard() {
	rec := httptest.NewRecorder()
	w, _ := sse.NewWriter(rec)
	revoked := make(chan struct{}, 1)
	g := sse.Guard{
		Signal: revoked,
		Check:  func(context.Context) error { return sse.ErrForbidden },
	}
	revoked <- struct{}{}
	err := g.Run(context.Background(), w)
	fmt.Println(err)
	fmt.Print(rec.Body.String())
	// Output:
	// sse: guard closed stream: sse: forbidden
	// event: end
	// data: {"reason":"forbidden"}
	//
}
