package headless

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// stuckProcess has stopped reading its input: Write blocks, even after
// Close, until the process exits (as with a full pipe).
type stuckProcess struct {
	exited chan struct{}
	once   sync.Once
}

func (p *stuckProcess) Write([]byte) (int, error) {
	<-p.exited
	return 0, syscall.EPIPE
}
func (p *stuckProcess) Close() error          { return nil }
func (p *stuckProcess) stdin() io.WriteCloser { return p }
func (p *stuckProcess) wait() error {
	<-p.exited
	return &hostexec.ExitError{Code: 143, Signal: "TERM"}
}
func (p *stuckProcess) exit() { p.once.Do(func() { close(p.exited) }) }
func (p *stuckProcess) signal(_ context.Context, sig os.Signal) error {
	if sig == syscall.SIGTERM {
		p.exit()
	}
	return nil
}

func stuckStart(ctx context.Context, _ *hostexec.Host, _ procSpec) (process, error) {
	p := &stuckProcess{exited: make(chan struct{})}
	go func() {
		<-ctx.Done()
		p.exit()
	}()
	return p, nil
}

// A Send blocked on standard input is released by Close, and Close
// returns after the grace periods.
func TestCloseReleasesBlockedSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newSession(&config{grace: 200 * time.Millisecond}, false)
		pr, pw := io.Pipe()
		p := &stuckProcess{exited: make(chan struct{})}
		s.proc, s.kill = p, p.exit
		go s.waitProcess(pw)
		go s.read(pr)

		sent := make(chan error, 1)
		go func() { _, err := s.SendText(context.Background(), "hi"); sent <- err }()
		synctest.Wait()
		began := time.Now()
		_ = s.Close()
		if got := time.Since(began); got > time.Second {
			t.Errorf("Close took %v", got)
		}
		if err := <-sent; err == nil {
			t.Error("blocked Send returned nil")
		}
	})
}

// Canceling a Query's context returns even when stdin is blocked.
func TestQueryCancelWithBlockedStdin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := New(func(c *config) { c.start = stuckStart }, WithShutdownGrace(200*time.Millisecond))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range c.Query(ctx, "hi") { //nolint:errcheck // only the end of the stream matters here
			}
		}()
		synctest.Wait()
		cancel()
		<-done
	})
}

func TestRedactedCommand(t *testing.T) {
	t.Parallel()
	got := redactedCommand(Command{Path: "claude", Args: []string{"--mcp-config", "{\"token\":\"secret\"}", "--mcp-config={\"t\":\"secret\"}", "--settings", "{\"env\":\"secret\"}", "--settings={\"k\":\"secret\"}", "-p"}})
	if strings.Contains(got, "secret") || !strings.Contains(got, "-p") {
		t.Fatalf("redactedCommand = %s", got)
	}
}

func TestLineWriterManyLines(t *testing.T) {
	t.Parallel()
	var n int
	w := &lineWriter{fn: func(string) { n++ }}
	chunk := []byte(strings.Repeat("line\n", 200000) + "tail")
	_, _ = w.Write(chunk)
	w.flush()
	if n != 200001 {
		t.Fatalf("lines = %d", n)
	}
}
