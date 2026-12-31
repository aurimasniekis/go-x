package wsserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/wsserver"
)

// Two routes make a socket: one hands the signed-in page a ticket, the other
// accepts the WebSocket that presents it.
func ExampleServer() {
	srv := httptest.NewUnstartedServer(nil)
	publicURL := "http://" + srv.Listener.Addr().String()

	tickets, err := wsserver.NewTickets()
	if err != nil {
		fmt.Println(err)
		return
	}
	ws, err := wsserver.New(publicURL, tickets)
	if err != nil {
		fmt.Println(err)
		return
	}

	// In an application both values come from the authenticated session and
	// the route, after it has checked that the user may use the resource.
	subject := wsserver.Subject{UserID: "alice", SessionID: "ses_1", Resource: "echo"}

	mux := http.NewServeMux()
	// Behind the session, origin and CSRF checks.
	mux.HandleFunc("POST /echo/ticket", func(w http.ResponseWriter, r *http.Request) {
		ticket, err := tickets.Issue(r.Context(), subject)
		if err != nil {
			http.Error(w, "no ticket", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, ticket.Protocol.Reveal())
	})
	mux.HandleFunc("GET /echo/socket", func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Accept(w, r, wsserver.Upgrade{
			Subject:   subject,
			Protocols: []string{"echo.v1"},
			Guard:     wsserver.Guard{Check: func(context.Context) error { return nil }},
		})
		if err != nil {
			return // Accept has answered.
		}
		defer func() { _ = conn.Close(wsserver.StatusNormal, "") }()
		for {
			typ, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if err := conn.Send(r.Context(), wsserver.Bulk, typ, data); err != nil {
				return
			}
		}
	})
	srv.Config.Handler = mux
	srv.Start()
	defer srv.Close()

	// What the page does in the browser.
	ctx := context.Background()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/echo/ticket", nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	ticket, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		fmt.Println(err)
		return
	}

	page, _, err := websocket.Dial(ctx, srv.URL+"/echo/socket", &websocket.DialOptions{ //nolint:bodyclose // the library leaves no body to close
		HTTPHeader:   http.Header{"Origin": {publicURL}},
		Subprotocols: []string{"echo.v1", string(ticket)},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = page.CloseNow() }()
	if err := page.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		fmt.Println(err)
		return
	}
	_, reply, err := page.Read(ctx)
	fmt.Println(string(reply), err)
	_ = page.Close(websocket.StatusNormalClosure, "")
	// Output: hello <nil>
}

// A ticket works once, and only for what it was issued for.
func ExampleTickets() {
	ctx := context.Background()
	tickets, err := wsserver.NewTickets()
	if err != nil {
		fmt.Println(err)
		return
	}
	subject := wsserver.Subject{UserID: "alice", SessionID: "ses_1", Resource: "terminal:42"}
	ticket, err := tickets.Issue(ctx, subject)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(ticket.Protocol)
	fmt.Println(tickets.Redeem(ctx, ticket.Protocol.Reveal(), subject))
	fmt.Println(tickets.Redeem(ctx, ticket.Protocol.Reveal(), subject))
	// Output:
	// [REDACTED]
	// <nil>
	// wsserver: ticket refused
}

// demo serves one socket that handle drives, connects to it as a signed-in
// page would, and returns the page's end.
func demo(guard wsserver.Guard, handle func(*wsserver.Conn), opts ...wsserver.ConnOption) (
	ws *wsserver.Server, page *websocket.Conn, stop func(), err error,
) {
	subject := wsserver.Subject{UserID: "alice", SessionID: "ses_1", Resource: "demo"}
	srv := httptest.NewUnstartedServer(nil)
	publicURL := "http://" + srv.Listener.Addr().String()
	tickets, err := wsserver.NewTickets()
	if err != nil {
		return nil, nil, nil, err
	}
	if ws, err = wsserver.New(publicURL, tickets); err != nil {
		return nil, nil, nil, err
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Accept(w, r, wsserver.Upgrade{
			Subject: subject, Protocols: []string{"demo.v1"}, Guard: guard,
		}, opts...)
		if err != nil {
			return
		}
		handle(conn)
		<-conn.Done()
	})
	srv.Start()
	ticket, err := tickets.Issue(context.Background(), subject)
	if err != nil {
		srv.Close()
		return nil, nil, nil, err
	}
	page, _, err = websocket.Dial(context.Background(), srv.URL, &websocket.DialOptions{ //nolint:bodyclose // the library leaves no body to close
		HTTPHeader:   http.Header{"Origin": {publicURL}},
		Subprotocols: []string{"demo.v1", ticket.Protocol.Reveal()},
	})
	if err != nil {
		srv.Close()
		return nil, nil, nil, err
	}
	return ws, page, func() {
		_ = page.CloseNow()
		srv.Close()
	}, nil
}

// readAll returns the page's messages and how the connection ended.
func readAll(page *websocket.Conn) (messages []string, end string) {
	for {
		_, data, err := page.Read(context.Background())
		if err != nil {
			if closed, ok := errors.AsType[websocket.CloseError](err); ok {
				return messages, strings.TrimSpace(strconv.Itoa(int(closed.Code)) + " " + closed.Reason)
			}
			return messages, "cut"
		}
		messages = append(messages, string(data))
	}
}

func signedIn(context.Context) error { return nil }

// A session's watch ends its socket as soon as the user signs out. demo
// stands for the server and the page; see ExampleServer.
func ExampleGuard() {
	ctx := context.Background()
	sessions, err := session.NewManager(session.NewMemoryStore(),
		session.WithRevocations(session.NewRevocations()))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, sess, err := sessions.Create(ctx, session.CreateInput{UserID: "alice"})
	if err != nil {
		fmt.Println(err)
		return
	}

	// Watch before Accept, so that no sign-out goes unnoticed.
	watch := sessions.Watch(sess)
	defer watch.Close()
	guard := wsserver.Guard{
		Signal: watch.C,
		Every:  time.Minute,
		Check: func(ctx context.Context) error {
			// Validate, not Authenticate: an open socket is not activity.
			_, err := sessions.Validate(ctx, token)
			return err
		},
	}

	_, page, stop, err := demo(guard, func(*wsserver.Conn) {})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer stop()

	if err := sessions.Revoke(ctx, token, ""); err != nil {
		fmt.Println(err)
		return
	}
	_, end := readAll(page)
	fmt.Println(end)
	// Output: 1008 session ended
}

// Behind middleware that cancels the request's context at sign-out, the
// context is the guard.
func ExampleContextGuard() {
	signedOut := errors.New("signed out")
	cancels := make(chan context.CancelCauseFunc, 1)

	tickets, err := wsserver.NewTickets()
	if err != nil {
		fmt.Println(err)
		return
	}
	srv := httptest.NewUnstartedServer(nil)
	publicURL := "http://" + srv.Listener.Addr().String()
	ws, err := wsserver.New(publicURL, tickets)
	if err != nil {
		fmt.Println(err)
		return
	}
	subject := wsserver.Subject{UserID: "alice", SessionID: "ses_1", Resource: "demo"}
	socket := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Accept(w, r, wsserver.Upgrade{
			Subject: subject, Protocols: []string{"demo.v1"}, Guard: wsserver.ContextGuard(),
		})
		if err != nil {
			return
		}
		<-conn.Done()
	})
	// Stands for middleware such as webapi.API.EndWithSession.
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		cancels <- cancel
		socket.ServeHTTP(w, r.WithContext(ctx))
	})
	srv.Start()
	defer srv.Close()

	ticket, err := tickets.Issue(context.Background(), subject)
	if err != nil {
		fmt.Println(err)
		return
	}
	page, _, err := websocket.Dial(context.Background(), srv.URL, &websocket.DialOptions{ //nolint:bodyclose // the library leaves no body to close
		HTTPHeader:   http.Header{"Origin": {publicURL}},
		Subprotocols: []string{"demo.v1", ticket.Protocol.Reveal()},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = page.CloseNow() }()

	(<-cancels)(signedOut)
	_, end := readAll(page)
	fmt.Println(end)
	// Output: 1008 session ended
}

// A terminal sends output as Bulk and status as Control, which passes queued
// output. The exit message is Bulk too, so that it stays behind the last of
// the output.
func ExampleConn_Send() {
	_, page, stop, err := demo(wsserver.Guard{Check: signedIn}, func(conn *wsserver.Conn) {
		ctx := context.Background()
		for _, out := range []string{"$ make\n", "ok\n"} {
			// Send waits while the queue is full, which slows the process.
			if err := conn.Send(ctx, wsserver.Bulk, wsserver.Binary, []byte(out)); err != nil {
				return
			}
		}
		if err := conn.Send(ctx, wsserver.Control, wsserver.Text, []byte("resized")); err != nil {
			return
		}
		if err := conn.Send(ctx, wsserver.Bulk, wsserver.Text, []byte("exit 0")); err != nil {
			return
		}
		_ = conn.Close(wsserver.StatusNormal, "")
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer stop()

	messages, end := readAll(page)
	for _, m := range messages {
		// The status can arrive anywhere among the output.
		if m != "resized" {
			fmt.Printf("%q\n", m)
		}
	}
	fmt.Println(end)
	// Output:
	// "$ make\n"
	// "ok\n"
	// "exit 0"
	// 1000
}

// A log view would rather lose lines than fall behind: TrySend, count what
// did not fit and say so.
func ExampleConn_TrySend() {
	const lines = 100
	_, page, stop, err := demo(wsserver.Guard{Check: signedIn}, func(conn *wsserver.Conn) {
		dropped := 0
		for i := range lines {
			err := conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("line "+strconv.Itoa(i)))
			if errors.Is(err, wsserver.ErrQueueFull) {
				dropped++
			} else if err != nil {
				return
			}
		}
		report := []byte("dropped " + strconv.Itoa(dropped))
		if err := conn.Send(context.Background(), wsserver.Control, wsserver.Text, report); err != nil {
			return
		}
		_ = conn.Close(wsserver.StatusNormal, "")
	}, wsserver.WithBulkQueue(8, 1<<10))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer stop()

	messages, _ := readAll(page)
	received, dropped := 0, 0
	for _, m := range messages {
		if n, ok := strings.CutPrefix(m, "dropped "); ok {
			dropped, _ = strconv.Atoi(n)
		} else {
			received++
		}
	}
	fmt.Println(received+dropped == lines)
	// Output: true
}

// WithCloseStatus gives the page a close code of the application's own.
func ExampleWithCloseStatus() {
	signal := make(chan struct{}, 1)
	signedOut := make(chan struct{})
	guard := wsserver.Guard{Signal: signal, Check: func(context.Context) error {
		select {
		case <-signedOut:
			return wsserver.ErrSessionEnded
		default:
			return nil
		}
	}}
	status := wsserver.WithCloseStatus(func(cause error) (wsserver.StatusCode, string, bool) {
		if errors.Is(cause, wsserver.ErrSessionEnded) {
			return 4401, "sign in again", true
		}
		return 0, "", false // the default
	})

	_, page, stop, err := demo(guard, func(*wsserver.Conn) {}, status)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer stop()

	close(signedOut)
	signal <- struct{}{}
	_, end := readAll(page)
	fmt.Println(end)
	// Output: 4401 sign in again
}

// Shutdown ends the open sockets and waits for them; net/http does not.
func ExampleServer_Shutdown() {
	ws, page, stop, err := demo(wsserver.Guard{Check: signedIn}, func(*wsserver.Conn) {})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer stop()

	ended := make(chan string)
	go func() {
		_, end := readAll(page)
		ended <- end
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fmt.Println(ws.Shutdown(ctx))
	fmt.Println(<-ended)
	// Output:
	// <nil>
	// 1001
}
