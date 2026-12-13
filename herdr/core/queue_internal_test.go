package core

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
)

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

// TestCancelledCallsLeaveTheWriteQueue checks that calls canceled before
// they were written do not pile up behind a core that stopped reading.
func TestCancelledCallsLeaveTheWriteQueue(t *testing.T) {
	t.Parallel()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		buf := make([]byte, 256)
		n, _ := server.Read(buf) // the hello line
		_ = n
		_, _ = io.WriteString(server, `{"jsonrpc":"2.0","id":0,"result":{"framed":true,"generation":1,"methods":[],"features":[]}}`+"\n")
	}()
	sc := &signalConn{Conn: client, wrote: make(chan struct{}, 1)}
	c, err := NewClient(t.Context(), sc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	select { // the hello's own write
	case <-sc.wrote:
	default:
	}
	params := strings.Repeat("x", 64<<10)
	// Put one frame in flight, blocked in Write: the writer is now stuck.
	stuck, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = c.Call(stuck, "stuck", params, nil) }()
	<-sc.wrote
	for range 20 {
		cctx, ccancel := context.WithCancel(t.Context())
		errc := make(chan error, 1)
		go func() { errc <- c.Call(cctx, "m", params, nil) }()
		// Cancel only once the call is past its early ctx check.
		for {
			c.mu.Lock()
			n := len(c.pending)
			c.mu.Unlock()
			if n > 1 { // the stuck call is pending too
				break
			}
			runtime.Gosched()
		}
		ccancel()
		if err := <-errc; !errors.Is(err, context.Canceled) {
			t.Fatalf("call = %v", err)
		}
	}
	c.mu.Lock()
	n := len(c.writeq)
	c.mu.Unlock()
	// The stuck call's own frame is held by the writer, not queued; only
	// a cancel request for it may wait.
	if n > 1 {
		t.Fatalf("write queue holds %d frames after every call was canceled", n)
	}
}
