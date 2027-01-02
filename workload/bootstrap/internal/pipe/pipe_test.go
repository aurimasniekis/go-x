package pipe_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/pipe"
)

// socketDir returns a private directory with a short name: a socket path is
// short, and t.TempDir is long and readable by others.
func socketDir(tb testing.TB) string {
	tb.Helper()
	dir, err := os.MkdirTemp("", "p") //nolint:usetesting // t.TempDir is too long for a socket path
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func upstream(tb testing.TB) net.Listener {
	tb.Helper()
	l, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = l.Close() })
	return l
}

type running struct {
	socket string
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// start runs a pipe until the end of the test and returns once it is ready.
func start(tb testing.TB, c pipe.Config) *running {
	tb.Helper()
	if c.Socket == "" {
		c.Socket = filepath.Join(socketDir(tb), "s")
	}
	ctx, cancel := context.WithCancel(tb.Context())
	r := &running{socket: c.Socket, cancel: cancel, done: make(chan struct{})}
	ready := make(chan struct{})
	c.Ready = func() { close(ready) }
	go func() {
		defer close(r.done)
		r.err = pipe.Run(ctx, c)
	}()
	tb.Cleanup(func() {
		cancel()
		<-r.done
	})
	select {
	case <-ready:
	case <-r.done:
		tb.Fatal(r.err)
	}
	return r
}

// bounded makes a test that would hang fail instead.
func bounded(tb testing.TB, c net.Conn) net.Conn {
	tb.Helper()
	if err := c.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}

func dial(tb testing.TB, r *running) *net.UnixConn {
	tb.Helper()
	c, err := (&net.Dialer{}).DialContext(tb.Context(), "unix", r.socket)
	if err != nil {
		tb.Fatal(err)
	}
	u, ok := bounded(tb, c).(*net.UnixConn)
	if !ok {
		tb.Fatal("not a Unix connection")
	}
	return u
}

func accept(tb testing.TB, l net.Listener) *net.TCPConn {
	tb.Helper()
	c, err := l.Accept()
	if err != nil {
		tb.Fatal(err)
	}
	t, ok := bounded(tb, c).(*net.TCPConn)
	if !ok {
		tb.Fatal("not a TCP connection")
	}
	return t
}

// send writes s to one end and reads it at the other.
func send(tb testing.TB, from, to net.Conn, s string) {
	tb.Helper()
	if _, err := io.WriteString(from, s); err != nil {
		tb.Fatal(err)
	}
	got := make([]byte, len(s))
	if _, err := io.ReadFull(to, got); err != nil || string(got) != s {
		tb.Fatalf("read %q, %v; want %q", got, err, s)
	}
}

func ended(tb testing.TB, c net.Conn) {
	tb.Helper()
	n, err := c.Read(make([]byte, 1))
	if n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		tb.Errorf("read %d bytes, %v; want the end", n, err)
	}
}

// It dials the configured address and no other, and the socket is for its user
// only.
func TestCopies(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	var mu sync.Mutex
	var dialed []string
	r := start(t, pipe.Config{Address: l.Addr().String(), Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, network+" "+address)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}})

	info, err := os.Lstat(r.socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Type() != fs.ModeSocket || info.Mode().Perm() != 0o600 {
		t.Errorf("mode of the socket = %s", info.Mode())
	}

	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "GET /other.example.com:443\n")
	send(t, g, w, "answer")

	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 1 || dialed[0] != "tcp "+l.Addr().String() {
		t.Errorf("dialed %q", dialed)
	}
}

// The end of one direction is passed on, and the other goes on.
func TestHalfClose(t *testing.T) {
	t.Parallel()
	for name, workloadFirst := range map[string]bool{"workload first": true, "gateway first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := upstream(t)
			r := start(t, pipe.Config{Address: l.Addr().String()})
			var first, second interface {
				net.Conn
				CloseWrite() error
			}
			w := dial(t, r)
			first, second = w, accept(t, l)
			if !workloadFirst {
				first, second = second, first
			}
			send(t, first, second, "request")
			if err := first.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if n, err := second.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("read %d, %v; want io.EOF", n, err)
			}
			send(t, second, first, "late answer")
			if err := second.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if n, err := first.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
				t.Errorf("read %d, %v; want io.EOF", n, err)
			}
		})
	}
}

// A side that stops reading does not cut what it still sends.
func TestSideStopsReading(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("shutting down the reading side fails the peer's writes on Linux")
	}
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String()})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "one")
	if err := w.CloseRead(); err != nil {
		t.Fatal(err)
	}
	// More than the buffers on the way hold: this returns only once the pipe
	// has seen its write fail and drops what still comes.
	if _, err := g.Write(make([]byte, 64<<20)); err != nil {
		t.Fatal(err)
	}
	send(t, w, g, "two")
	if err := w.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if n, err := g.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("read %d, %v; want io.EOF", n, err)
	}
}

func TestBrokenGatewayConnectionCutsBoth(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String()})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "x")
	if err := errors.Join(g.SetLinger(0), g.Close()); err != nil {
		t.Fatal(err)
	}
	ended(t, w)
}

func TestConnectionLimit(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), MaxConnections: 1})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "first")
	ended(t, dial(t, r))
	ended(t, dial(t, r))
	send(t, w, g, "still")

	// The place is free again once the first connection has ended.
	if err := errors.Join(w.Close(), g.Close()); err != nil {
		t.Fatal(err)
	}
	placeFrees(t, r, l)
}

// placeFrees dials the pipe until a connection is taken and reaches l.
func placeFrees(t *testing.T, r *running, l net.Listener) {
	t.Helper()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	for {
		next := dial(t, r)
		refused := make(chan struct{})
		go func() {
			_, _ = next.Read(make([]byte, 1))
			close(refused)
		}()
		select {
		case c := <-accepted:
			send(t, next, bounded(t, c), "second")
			return
		case <-refused:
			runtime.Gosched()
		case <-t.Context().Done():
			t.Fatal("no place")
		}
	}
}

func TestIdleTimeout(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), IdleTimeout: 100 * time.Millisecond})
	w := dial(t, r)
	g := accept(t, l)
	ended(t, w)
	ended(t, g)
}

// trickle sends a byte at a time from one end to the other, for longer than
// limit.
func trickle(t *testing.T, from, to net.Conn, limit time.Duration) {
	t.Helper()
	tick := time.NewTicker(limit / 20)
	defer tick.Stop()
	for range 30 {
		<-tick.C
		send(t, from, to, "x")
	}
}

// A connection that moves bytes, in one direction alone, is not idle.
func TestActivityResetsIdleTimeout(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), IdleTimeout: time.Second})
	w := dial(t, r)
	g := accept(t, l)
	trickle(t, g, w, time.Second)
}

// Once a side has ended, the other direction has to keep moving: the side that
// ended may have closed the connection altogether, and an answer that never
// comes must not hold a place.
func TestHalfClosedTimeout(t *testing.T) {
	t.Parallel()
	for name, workloadEnds := range map[string]bool{"workload ended": true, "gateway ended": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := upstream(t)
			r := start(t, pipe.Config{Address: l.Addr().String(), HalfClosedTimeout: 500 * time.Millisecond})
			w := dial(t, r)
			g := accept(t, l)
			var ends, other interface {
				net.Conn
				CloseWrite() error
			} = w, g
			if !workloadEnds {
				ends, other = g, w
			}
			send(t, w, g, "hello")
			if err := ends.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if n, err := other.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("read %d, %v; want io.EOF", n, err)
			}
			// The other side answers once and then stays silent: the short
			// limit still applies after that byte.
			send(t, other, ends, "late")
			ended(t, ends)
		})
	}
}

func TestClosedConnectionFreesItsPlace(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), MaxConnections: 1, HalfClosedTimeout: 50 * time.Millisecond})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "hello")
	// As the relay gives up on a gateway that does not answer.
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	placeFrees(t, r, l)
}

// A half-closed connection that still moves data goes on.
func TestHalfClosedConnectionThatMovesGoesOn(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), HalfClosedTimeout: time.Second})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "request")
	if err := w.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	trickle(t, g, w, time.Second)
}

// A pipe that stops leaves the socket of the pipe that took its path.
func TestOldPipeLeavesNewSocket(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	older := start(t, pipe.Config{Address: l.Addr().String()})
	newer := start(t, pipe.Config{Socket: older.socket, Address: l.Addr().String(), ShutdownTimeout: time.Millisecond})
	older.cancel()
	<-older.done
	send(t, dial(t, newer), accept(t, l), "served")
	newer.cancel()
	<-newer.done
	if _, err := os.Lstat(newer.socket); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is left: %v", err)
	}
}

func TestDialTimeout(t *testing.T) {
	t.Parallel()
	r := start(t, pipe.Config{
		Address: "gateway.example.com:7443", DialTimeout: 50 * time.Millisecond,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	ended(t, dial(t, r))
}

// A workload chooses how often it connects: failures are not all logged.
func TestDialFailuresAreThrottled(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var log strings.Builder
	r := start(t, pipe.Config{
		Address: "gateway.example.com:7443",
		Logger: slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return log.Write(p)
		}), nil)),
		Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route") },
	})
	for range 3 {
		ended(t, dial(t, r))
	}
	r.cancel()
	<-r.done
	mu.Lock()
	defer mu.Unlock()
	if n := strings.Count(log.String(), "dial failed"); n != 1 {
		t.Errorf("%d warnings: %s", n, log.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// closed waits until the socket is gone. It does not dial: a connection that got
// in before that would be one more to wait for.
func closed(t *testing.T, socket string) {
	t.Helper()
	for {
		if _, err := os.Lstat(socket); errors.Is(err, fs.ErrNotExist) {
			return
		}
		if t.Context().Err() != nil {
			t.Fatal("the socket is still there")
		}
		runtime.Gosched()
	}
}

// On shutdown no connection is taken any more, and open ones may end.
func TestShutdownWaits(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), ShutdownTimeout: time.Hour})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "before")
	r.cancel()
	closed(t, r.socket)
	if c, err := (&net.Dialer{}).DialContext(t.Context(), "unix", r.socket); err == nil {
		t.Error("a new connection was taken")
		_ = c.Close()
	}
	send(t, w, g, "during")
	send(t, g, w, "answer")
	select {
	case <-r.done:
		t.Fatal("ended with a connection open")
	default:
	}
	if err := errors.Join(w.Close(), g.Close()); err != nil {
		t.Fatal(err)
	}
	<-r.done
	if r.err != nil {
		t.Errorf("Run = %v", r.err)
	}
}

// What does not end in time is cut.
func TestShutdownCuts(t *testing.T) {
	t.Parallel()
	l := upstream(t)
	r := start(t, pipe.Config{Address: l.Addr().String(), ShutdownTimeout: 20 * time.Millisecond})
	w := dial(t, r)
	g := accept(t, l)
	send(t, w, g, "before")
	r.cancel()
	<-r.done
	if r.err != nil {
		t.Errorf("Run = %v", r.err)
	}
	ended(t, w)
	ended(t, g)
}

func TestStaleSocketIsRemoved(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(socketDir(t), "s")
	old, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	// As a killed process leaves it: the file stays, nothing listens.
	unix, ok := old.(*net.UnixListener)
	if !ok {
		t.Fatal("not a Unix listener")
	}
	unix.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	l := upstream(t)
	r := start(t, pipe.Config{Socket: socket, Address: l.Addr().String()})
	send(t, dial(t, r), accept(t, l), "served")
}

func TestRefuses(t *testing.T) {
	t.Parallel()
	// run expects Run to fail at once.
	run := func(t *testing.T, socket string) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		err := pipe.Run(ctx, pipe.Config{Socket: socket, Address: "127.0.0.1:1", Ready: cancel})
		if err == nil {
			t.Fatalf("Run served %s", socket)
		}
		return err
	}
	for name, put := range map[string]func(path string) error{
		"a file":      func(path string) error { return os.WriteFile(path, []byte("keep"), 0o600) },
		"a directory": func(path string) error { return os.Mkdir(path, 0o700) },
		"a link to a socket": func(path string) error {
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path+".real")
			if err != nil {
				return err
			}
			t.Cleanup(func() { _ = l.Close() })
			return os.Symlink(path+".real", path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(socketDir(t), "s")
			if err := put(path); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			_ = run(t, path)
			if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
				t.Errorf("what was there is gone: %v", err)
			}
		})
	}
	t.Run("an open directory", func(t *testing.T) {
		t.Parallel()
		dir := socketDir(t)
		if err := os.Chmod(dir, 0o710); err != nil { //nolint:gosec // G302: the case under test
			t.Fatal(err)
		}
		_ = run(t, filepath.Join(dir, "s"))
	})
	t.Run("the directory of another user", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root owns the root directory")
		}
		// The mode of the root directory would refuse it too.
		if err := run(t, "/s"); !strings.Contains(err.Error(), "belongs to another user") {
			t.Errorf("Run = %v", err)
		}
	})
	t.Run("a link to a directory", func(t *testing.T) {
		t.Parallel()
		link := filepath.Join(socketDir(t), "d")
		if err := os.Symlink(socketDir(t), link); err != nil {
			t.Fatal(err)
		}
		_ = run(t, filepath.Join(link, "s"))
	})
	t.Run("no directory", func(t *testing.T) {
		t.Parallel()
		_ = run(t, filepath.Join(socketDir(t), "missing", "s"))
	})
}

func BenchmarkPipe(b *testing.B) {
	l := upstream(b)
	r := start(b, pipe.Config{Address: l.Addr().String()})
	w := dial(b, r)
	g := accept(b, l)
	if err := errors.Join(w.SetDeadline(time.Time{}), g.SetDeadline(time.Time{})); err != nil {
		b.Fatal(err)
	}
	chunk, got := make([]byte, 32*1024), make([]byte, 32*1024)
	b.SetBytes(int64(len(chunk)))
	for b.Loop() {
		if _, err := w.Write(chunk); err != nil {
			b.Fatal(err)
		}
		if _, err := io.ReadFull(g, got); err != nil {
			b.Fatal(err)
		}
	}
}
