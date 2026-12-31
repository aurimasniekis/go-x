package wsserver_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/wsserver"
)

const (
	origin   = "https://app.example.com"
	protocol = "terminal.v1"
)

// pipeListener serves net.Pipe connections: they have no buffer, so a peer
// that does not read blocks the writer at once.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	// wrap, when set, wraps the server's end of each connection.
	wrap func(net.Conn) net.Conn
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "pipe"} }

func (l *pipeListener) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	if l.wrap != nil {
		server = l.wrap(server)
	}
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) client() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: l.dial, DisableKeepAlives: true}}
}

func subject() wsserver.Subject {
	return wsserver.Subject{UserID: "alice", SessionID: "ses_1", Resource: "terminal:42"}
}

func goodGuard() wsserver.Guard {
	return wsserver.Guard{Check: func(context.Context) error { return nil }}
}

// env is a server on an in-memory listener. It lives in a synctest bubble.
type env struct {
	t       *testing.T
	tickets *wsserver.Tickets
	ws      *wsserver.Server
	ln      *pipeListener
	http    *http.Server
	logs    *logBuffer

	// upgrade builds what the handler accepts; opts go to Accept.
	upgrade func(r *http.Request) wsserver.Upgrade
	opts    []wsserver.ConnOption
	// handle runs in the handler after Accept; the default waits for the
	// end of the connection.
	handle func(c *wsserver.Conn, r *http.Request)

	accepted chan *wsserver.Conn
	refused  chan error
}

func newEnv(t *testing.T, opts ...wsserver.ServerOption) *env {
	t.Helper()
	e := &env{
		t:        t,
		ln:       newPipeListener(),
		logs:     &logBuffer{},
		accepted: make(chan *wsserver.Conn, 64),
		refused:  make(chan error, 64),
		upgrade: func(*http.Request) wsserver.Upgrade {
			return wsserver.Upgrade{Subject: subject(), Protocols: []string{protocol}, Guard: goodGuard()}
		},
		handle: func(c *wsserver.Conn, _ *http.Request) { <-c.Done() },
	}
	var err error
	if e.tickets, err = wsserver.NewTickets(); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	all := append([]wsserver.ServerOption{wsserver.WithLogger(logger)}, opts...)
	if e.ws, err = wsserver.New(origin, e.tickets, all...); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/socket/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, err := e.ws.Accept(w, r, e.upgrade(r), e.opts...)
		if err != nil {
			e.refused <- err
			return
		}
		e.accepted <- c
		e.handle(c, r)
	})
	// net/http reports recovered panics here.
	e.http = &http.Server{Handler: mux, ReadHeaderTimeout: time.Hour, ErrorLog: log.New(e.logs, "", 0)}
	return e
}

// run runs f in a bubble with a serving env and checks that everything the
// env started has ended.
func run(t *testing.T, f func(t *testing.T, e *env), opts ...wsserver.ServerOption) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, opts...)
		served := make(chan error, 1)
		go func() { served <- e.http.Serve(e.ln) }()
		defer func() {
			if err := e.ws.Shutdown(context.WithoutCancel(t.Context())); err != nil {
				t.Error(err)
			}
			if err := e.http.Close(); err != nil {
				t.Error(err)
			}
			if err := <-served; !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
		}()
		f(t, e)
	})
}

func (e *env) ticket(s wsserver.Subject) string {
	e.t.Helper()
	tk, err := e.tickets.Issue(e.t.Context(), s)
	if err != nil {
		e.t.Fatal(err)
	}
	return tk.Protocol.Reveal()
}

type client struct {
	t    *testing.T
	ws   *websocket.Conn
	conn *wsserver.Conn
}

// connect opens a socket with a fresh ticket and returns both ends.
func (e *env) connect() *client {
	e.t.Helper()
	c, resp, err := websocket.Dial(e.t.Context(), "ws://app.example.com/socket/42", &websocket.DialOptions{
		HTTPClient:   e.ln.client(),
		HTTPHeader:   http.Header{"Origin": {origin}},
		Subprotocols: []string{protocol, e.ticket(subject())},
	})
	if resp != nil && resp.Body != nil && err != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		e.t.Fatal(err)
	}
	select {
	case conn := <-e.accepted:
		return &client{t: e.t, ws: c, conn: conn}
	case err := <-e.refused:
		e.t.Fatal(err)
		return nil
	}
}

// drop closes the client without a close handshake.
func (c *client) drop() { _ = c.ws.CloseNow() }

func (c *client) read() (string, error) {
	_, b, err := c.ws.Read(c.t.Context())
	return string(b), err
}

func (c *client) mustRead(want string) {
	c.t.Helper()
	got, err := c.read()
	if err != nil || got != want {
		c.t.Fatalf("read %q, %v; want %q", got, err, want)
	}
}

// write and wantClose may run on their own goroutine.
func (c *client) write(s string) {
	c.t.Helper()
	if err := c.ws.Write(c.t.Context(), websocket.MessageText, []byte(s)); err != nil {
		c.t.Error(err)
	}
}

// closeStatus reads until the connection ends and returns the close code and
// reason, or -1 for a connection that was cut.
func (c *client) closeStatus() (int, string) {
	c.t.Helper()
	for {
		if _, err := c.read(); err != nil {
			if ce, ok := errors.AsType[websocket.CloseError](err); ok {
				return int(ce.Code), ce.Reason
			}
			return -1, ""
		}
	}
}

func (c *client) wantClose(code int, reason string) {
	c.t.Helper()
	if got, text := c.closeStatus(); got != code || text != reason {
		c.t.Errorf("close %d %q, want %d %q", got, text, code, reason)
	}
}

// wantNextClose is wantClose with no message before the close frame.
func (c *client) wantNextClose(code int, reason string) {
	c.t.Helper()
	got, err := c.read()
	ce, ok := errors.AsType[websocket.CloseError](err)
	if !ok || int(ce.Code) != code || ce.Reason != reason {
		c.t.Errorf("read %q, %v; want close %d %q", got, err, code, reason)
	}
}

func wantCause(t *testing.T, c *wsserver.Conn, target error) {
	t.Helper()
	<-c.Done()
	if err := c.Err(); !errors.Is(err, target) {
		t.Fatalf("cause = %v, want %v", err, target)
	}
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
