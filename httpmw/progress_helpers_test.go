package httpmw_test

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// deadlineWriter is a ResponseWriter that logs the deadlines set on it and
// the writes made, in order, like the connection behind net/http would see
// them. Each Write advances the clock by step to model time passing.
type deadlineWriter struct {
	*httptest.ResponseRecorder

	clock *fakeClock
	step  time.Duration
	mu    sync.Mutex
	log   []string
	wd    []time.Time // write deadlines, in order
	rd    []time.Time // read deadlines, in order

	hijackErr error
	hijacked  bool
}

func newDeadlineWriter(clock *fakeClock) *deadlineWriter {
	return &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), clock: clock}
}

func (w *deadlineWriter) SetWriteDeadline(t time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wd = append(w.wd, t)
	w.log = append(w.log, "wd")
	return nil
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rd = append(w.rd, t)
	w.log = append(w.log, "rd")
	return nil
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.log = append(w.log, fmt.Sprintf("write:%d", len(p)))
	w.mu.Unlock()
	w.clock.Advance(w.step)
	return w.ResponseRecorder.Write(p)
}

func (w *deadlineWriter) Flush() {
	w.mu.Lock()
	w.log = append(w.log, "flush")
	w.mu.Unlock()
	w.ResponseRecorder.Flush()
}

func (w *deadlineWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.log = append(w.log, "hijack")
	if w.hijackErr != nil {
		return nil, nil, w.hijackErr
	}
	w.hijacked = true
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(c1)), nil
}

func (w *deadlineWriter) events() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.log...)
}

func (w *deadlineWriter) writeDeadlines() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Time(nil), w.wd...)
}

func (w *deadlineWriter) readDeadlines() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Time(nil), w.rd...)
}

// pipeServer serves handler over in-memory net.Pipe connections: writes
// block until the peer reads, so a client that stops reading stalls the
// server exactly as a full socket buffer would, and deadlines work.
type pipeServer struct {
	srv   *http.Server
	conns chan net.Conn
	done  chan struct{}
	stop  chan struct{}
	once  sync.Once
}

func newPipeServer(tb testing.TB, h http.Handler) *pipeServer {
	tb.Helper()
	ps := &pipeServer{conns: make(chan net.Conn), done: make(chan struct{}), stop: make(chan struct{})}
	ps.srv = &http.Server{Handler: h, ReadHeaderTimeout: time.Minute}
	go func() {
		defer close(ps.done)
		_ = ps.srv.Serve(&pipeListener{ps: ps})
	}()
	tb.Cleanup(func() {
		_ = ps.srv.Close()
		<-ps.done
	})
	return ps
}

// dial returns the client end of a new connection.
func (ps *pipeServer) dial(tb testing.TB) net.Conn {
	tb.Helper()
	c, s := net.Pipe()
	select {
	case ps.conns <- s:
	case <-ps.done:
		tb.Fatal("server stopped")
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}

type pipeListener struct{ ps *pipeServer }

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ps.conns:
		return c, nil
	case <-l.ps.stop:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.ps.once.Do(func() { close(l.ps.stop) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }
