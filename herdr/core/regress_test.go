package core_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"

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
	c, err := core.NewClient(t.Context(), stalledCore(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { first <- c.Call(ctx, "a", nil, nil) }()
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
