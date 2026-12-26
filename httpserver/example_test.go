package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
)

// New fills every limit a zero Config leaves open with a safe default; a
// negative value turns one limit off.
func ExampleNew() {
	srv := httpserver.New(http.NotFoundHandler(), httpserver.Config{
		Addr:        ":8080",
		IdleTimeout: 30 * time.Second, // overrides the default
	})
	fmt.Println(srv.Addr)
	fmt.Println(srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	fmt.Println(srv.MaxHeaderBytes)
	// Output:
	// :8080
	// 10s 30s 1m0s 30s
	// 65536
}

// A Group runs a public server and a management server together. Run
// returns nil once its context ends and both servers have shut down.
func ExampleGroup() {
	public := http.NewServeMux()
	public.HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	})
	admin := http.NewServeMux()
	admin.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})

	var g httpserver.Group
	g.Add("public", httpserver.New(public, httpserver.Config{Addr: "127.0.0.1:0"}))
	g.Add("admin", httpserver.New(admin, httpserver.Config{Addr: "127.0.0.1:0"}))

	// Listen binds both ports before anything serves, so a taken port fails
	// here, and the ports the system chose for ":0" are known.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := g.Listen(ctx); err != nil {
		fmt.Println(err)
		return
	}
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }() // a main would pass a signal.NotifyContext

	fmt.Println(fetch(ctx, "http://"+g.Addr("public").String()+"/hello"))
	fmt.Println(fetch(ctx, "http://"+g.Addr("admin").String()+"/healthz"))

	cancel()
	fmt.Println("run:", <-done)
	// Output:
	// hello
	// ok
	// run: <nil>
}

// A long-lived handler, such as a server-sent events stream, selects on
// Draining to end its response cleanly when the group shuts down. It lifts
// the server's write timeout for itself with http.ResponseController
// instead of turning the timeout off for every handler.
func ExampleDraining() {
	streaming := make(chan struct{})
	events := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{}) // no write deadline for this stream
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		_ = rc.Flush()
		close(streaming)
		select {
		case <-httpserver.Draining(r.Context()):
			_, _ = io.WriteString(w, "event: shutdown\ndata: bye\n\n")
		case <-r.Context().Done(): // the client went away
		}
	})

	var g httpserver.Group
	g.Add("events", httpserver.New(events, httpserver.Config{Addr: "127.0.0.1:0"}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := g.Listen(ctx); err != nil {
		fmt.Println(err)
		return
	}
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()

	body := make(chan string, 1)
	go func() { body <- fetch(context.Background(), "http://"+g.Addr("events").String()+"/") }()
	<-streaming
	cancel() // shutdown starts; the stream sees Draining and finishes

	fmt.Print(<-body)
	fmt.Println("run:", <-done)
	// Output:
	// data: first
	//
	// event: shutdown
	// data: bye
	//
	// run: <nil>
}

// A handler passes StreamContext to whatever feeds its stream. The feed ends
// when the group shuts down, without the handler selecting on Draining.
func ExampleStreamContext() {
	// feed stands for a subscription or a watch that takes a context.
	feed := func(ctx context.Context) <-chan string {
		ch := make(chan string)
		go func() {
			defer close(ch)
			select {
			case ch <- "first":
			case <-ctx.Done():
				return
			}
			<-ctx.Done() // nothing more until the context ends
		}()
		return ch
	}

	streaming := make(chan struct{})
	events := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := httpserver.StreamContext(r.Context())
		defer cancel()
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		w.Header().Set("Content-Type", "text/event-stream")
		for msg := range feed(ctx) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
			_ = rc.Flush()
			close(streaming)
		}
		if errors.Is(context.Cause(ctx), httpserver.ErrDraining) {
			_, _ = io.WriteString(w, "event: shutdown\ndata: reconnect\n\n")
		}
	})

	var g httpserver.Group
	g.Add("events", httpserver.New(events, httpserver.Config{Addr: "127.0.0.1:0"}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := g.Listen(ctx); err != nil {
		fmt.Println(err)
		return
	}
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()

	body := make(chan string, 1)
	go func() { body <- fetch(context.Background(), "http://"+g.Addr("events").String()+"/") }()
	<-streaming
	cancel()

	fmt.Print(<-body)
	fmt.Println("run:", <-done)
	// Output:
	// data: first
	//
	// event: shutdown
	// data: reconnect
	//
	// run: <nil>
}

// fetch returns the body of a GET request, or the error.
func fetch(ctx context.Context, url string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err.Error()
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err.Error()
	}
	return string(b)
}
