package pipe

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// The defaults are what the documentation of bootstrap.PipeConfig says.
func TestDefaults(t *testing.T) {
	t.Parallel()
	c := Config{}.withDefaults()
	if c.MaxConnections != 1088 || c.IdleTimeout != 65*time.Minute || c.DialTimeout != 10*time.Second ||
		c.ShutdownTimeout != 5*time.Second || c.HalfClosedTimeout != 2*time.Minute || c.linger != 5*time.Second {
		t.Errorf("defaults = %+v", c)
	}
}

// flaky fails its first Accept, as a listener without a free descriptor does.
type flaky struct {
	net.Listener

	failed bool
}

func (f *flaky) Accept() (net.Conn, error) {
	if !f.failed {
		f.failed = true
		return nil, errors.New("too many open files")
	}
	return f.Listener.Accept()
}

func TestAcceptErrorDoesNotEnd(t *testing.T) {
	t.Parallel()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan struct{}, 1)
	c := Config{Dial: func(context.Context, string, string) (net.Conn, error) {
		dialed <- struct{}{}
		return nil, errors.New("no route")
	}}.withDefaults()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.serve(ctx, &flaky{Listener: l}) }()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	select {
	case <-dialed:
	case err := <-done:
		t.Fatalf("serve ended: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("serve = %v", err)
	}
}

// What is dropped for a side that stopped reading is read for a limited time.
func TestDrainHasDeadline(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("shutting down the reading side fails the peer's writes on Linux")
	}
	dir, err := os.MkdirTemp("", "p") //nolint:usetesting // t.TempDir is too long for a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan struct{}), make(chan error, 1)
	socket := filepath.Join(dir, "s")
	go func() {
		done <- Run(ctx, Config{
			Socket: socket, Address: l.Addr().String(), linger: 10 * time.Millisecond,
			ShutdownTimeout: time.Millisecond, Ready: func() { close(ready) },
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	})
	<-ready
	w, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	g, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	if err := w.CloseRead(); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 64*1024)
	for sent := 0; sent < 1<<30; sent += len(chunk) {
		if err := g.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Writer(g).Write(chunk); err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("write: %v; want it to block", err)
			}
			return
		}
	}
	t.Error("the pipe still reads what nobody takes")
}
