package core_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// stalledCore completes the hello, then never reads again, like a core
// that stopped draining its socket.
func stalledCore(t *testing.T) net.Conn {
	t.Helper()
	client, server := netPipe()
	go func() {
		br := bufio.NewReader(server)
		if _, err := br.ReadString('\n'); err != nil {
			return
		}
		_, _ = io.WriteString(server, `{"jsonrpc":"2.0","id":0,"result":{"framed":true,"generation":1,"methods":[],"features":[]}}`+"\n")
	}()
	t.Cleanup(func() { _ = server.Close() })
	return client
}

func TestCallCancelsWhileWriteBlocked(t *testing.T) {
	t.Parallel()
	sc := &signalConn{Conn: stalledCore(t), wrote: make(chan struct{}, 1)}
	c, err := core.NewClient(t.Context(), sc)
	if err != nil {
		t.Fatal(err)
	}
	wrote := sc.wrote
	select { // the hello's own write
	case <-wrote:
	default:
	}
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { first <- c.Call(ctx, "a", nil, nil) }()
	// Wait until the first frame is in flight, blocked in Write.
	<-wrote
	second := make(chan error, 1)
	ctx2, cancel2 := context.WithCancel(t.Context())
	go func() { second <- c.Call(ctx2, "b", nil, nil) }()
	cancel()
	cancel2()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first = %v", err)
	}
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Fatalf("second = %v", err)
	}
	if err := c.Close(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Close = %v", err)
	}
}

func TestCloseWhileWriteBlocked(t *testing.T) {
	t.Parallel()
	c, err := core.NewClient(t.Context(), stalledCore(t))
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() { errc <- c.Call(t.Context(), "a", nil, nil) }()
	_ = c.Close()
	if err := <-errc; !errors.Is(err, core.ErrClosed) {
		t.Fatalf("Call = %v", err)
	}
}

func TestConcurrentClose(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _ = c.Close() })
	}
	wg.Wait()
}

func TestWithLogger(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, fake := newClient(t, fakecore.Hello{}, nil, core.WithLogger(l))
	_ = fake.Send(0, wire.Data, []byte("not json"))
	_ = c.Close()
	if !bytes.Contains(buf.Bytes(), []byte("unreadable message")) {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestSubscriptionNextAfterClose(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := subscribe(t, c, fake, core.SubscribeRequest{})
	two := `{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":1}}` + "\n" +
		`{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":2}}` + "\n"
	if err := fake.Send(eventChannel, wire.Data, []byte(two)); err != nil {
		t.Fatal(err)
	}
	if ev, err := s.Next(t.Context()); err != nil || ev.Seq != 1 {
		t.Fatalf("first = %+v, %v", ev, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, core.ErrClosed) {
		t.Fatalf("Next after Close = %v, want ErrClosed", err)
	}
}

func TestStreamReadAfterClose(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{Features: []string{"attach"}}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	if err := fake.Send(streamChannel, wire.Data, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	if n, err := s.Read(buf); err != nil || n != 2 {
		t.Fatalf("Read = %d, %v", n, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Read(buf); !errors.Is(err, core.ErrClosed) || n != 0 {
		t.Fatalf("Read after Close = %d, %v, want ErrClosed", n, err)
	}
}

func TestStreamEmptyFramesAreBounded(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{Features: []string{"attach"}}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	// Nothing is read while the core floods empty frames, so they queue.
	for range 600_000 {
		if fake.Send(streamChannel, wire.Data, nil) != nil {
			break
		}
	}
	for {
		_, err := s.Next(t.Context())
		if err == nil {
			continue
		}
		if !errors.Is(err, core.ErrProtocol) {
			t.Fatalf("Next = %v, want ErrProtocol", err)
		}
		break
	}
}

// signalConn reports the start of every Write on wrote.
type signalConn struct {
	net.Conn
	wrote chan struct{}
}

func (s *signalConn) Write(p []byte) (int, error) {
	select {
	case s.wrote <- struct{}{}:
	default:
	}
	return s.Conn.Write(p)
}

// readingCore answers hello with the given methods and features, then
// runs script on the framed connection. Whatever script stops reading
// leaves the core stalled.
func readingCore(t *testing.T, methods, features []string, script func(br *bufio.Reader, conn net.Conn)) net.Conn {
	t.Helper()
	client, server := netPipe()
	go func() {
		br := bufio.NewReader(server)
		if _, err := br.ReadString('\n'); err != nil {
			return
		}
		hello, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 0, "result": map[string]any{
			"framed": true, "generation": 1, "methods": methods, "features": features,
		}})
		_, _ = server.Write(append(hello, '\n'))
		script(br, server)
	}()
	t.Cleanup(func() { _ = server.Close() })
	return client
}

// readRequest reads one framed JSON-RPC request.
func readRequest(br *bufio.Reader) (id json.RawMessage, method string, err error) {
	f, err := wire.Read(br)
	if err != nil {
		return nil, "", err
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	err = json.Unmarshal(f.Payload, &m)
	return m.ID, m.Method, err
}

func sendFrame(conn net.Conn, channel uint32, kind byte, payload []byte) {
	b, _ := wire.Append(nil, channel, kind, payload)
	_, _ = conn.Write(b)
}

func sendResult(conn net.Conn, id json.RawMessage, result string) {
	sendFrame(conn, 0, wire.Data, []byte(`{"jsonrpc":"2.0","id":`+string(id)+`,"result":`+result+`}`))
}

func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s still blocked after 10s", what)
	}
}

func TestPutCancelsWhenCoreStopsReading(t *testing.T) {
	t.Parallel()
	conn := readingCore(t,
		[]string{"terminal.put_begin", "terminal.put_chunk", "terminal.put_finish", "terminal.put_abort"},
		[]string{"put_chunks"},
		func(br *bufio.Reader, conn net.Conn) {
			for range 2 { // begin, then the chunk; then stop reading
				id, _, err := readRequest(br)
				if err != nil {
					return
				}
				if string(id) == "1" {
					sendResult(conn, id, "{}")
				}
			}
		})
	c, err := core.NewClient(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	within(t, "Put", func() {
		_, err = c.Put(ctx, core.PutRequest{Terminal: "t1", Name: "a.bin", Data: make([]byte, 2<<20)})
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Put = %v", err)
	}
	_ = c.Close()
}

func TestStreamNextCancelsWhenCoreStopsReading(t *testing.T) {
	t.Parallel()
	conn := readingCore(t, []string{"terminal.attach"}, nil, func(br *bufio.Reader, conn net.Conn) {
		id, _, err := readRequest(br)
		if err != nil {
			return
		}
		sendResult(conn, id, `{"channel":5,"terminal":`+terminalJSON+`}`)
		sendFrame(conn, 5, wire.Data, []byte("output"))
	})
	c, err := core.NewClient(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	within(t, "Stream.Next", func() { _, err = s.Next(ctx) })
	if err != nil {
		t.Fatalf("Next = %v", err)
	}
	// Close, too, only queues its CLOSE frame.
	within(t, "Stream.Close", func() { err = s.Close() })
	if err != nil {
		t.Fatalf("Close = %v", err)
	}
	_ = c.Close()
}

func TestSubscriptionNextCancelsWhenCoreStopsReading(t *testing.T) {
	t.Parallel()
	conn := readingCore(t, []string{"events.subscribe"}, nil, func(br *bufio.Reader, conn net.Conn) {
		id, _, err := readRequest(br)
		if err != nil {
			return
		}
		sendResult(conn, id, `{"seq":1,"channel":5,"terminals":[]}`)
		sendFrame(conn, 5, wire.Data, []byte("not a notification\n"))
	})
	c, err := core.NewClient(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Subscribe(t.Context(), core.SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	within(t, "Subscription.Next", func() { _, err = s.Next(ctx) })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Next = %v", err)
	}
	_ = c.Close()
}
