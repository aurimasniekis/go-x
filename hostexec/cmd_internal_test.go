package hostexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// fakeProcess wires a Cmd to fake signal and kill functions, as Start
// would, and records what the cancellation sequence does and when.
type fakeProcess struct {
	mu     sync.Mutex
	events []string
	start  time.Time
	c      *Cmd
}

func newFakeProcess(delay time.Duration, sig os.Signal) *fakeProcess {
	p := &fakeProcess{start: time.Now()}
	c := &Cmd{host: &Host{}, started: true, exited: make(chan struct{}), WaitDelay: delay, CancelSignal: sig}
	switch {
	case delay == 0:
		c.delay = DefaultWaitDelay
	case delay < 0:
		c.delay = -1
	default:
		c.delay = delay
	}
	c.signalFn = func(_ context.Context, name string, _ os.Signal) error {
		p.record("signal " + name)
		return nil
	}
	c.killFn = func() {
		p.record("kill")
		close(c.exited)
	}
	p.c = c
	return p
}

func (p *fakeProcess) record(e string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e+" @"+time.Since(p.start).String())
}

func (p *fakeProcess) got() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.events, ", ")
}

// TestCancelSequence checks the timing of cancellation: CancelSignal at
// once, then a kill after WaitDelay unless the program exits.
func TestCancelSequence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		delay time.Duration
		sig   os.Signal
		exit  time.Duration // when the program exits by itself; 0 = never
		want  string
	}{
		{"default kill", 0, nil, 0, "signal KILL @0s, kill @10s"},
		{"term then kill", 3 * time.Second, os.Interrupt, 0, "signal INT @0s, kill @3s"},
		{"exits in time", 3 * time.Second, os.Interrupt, time.Second, "signal INT @0s"},
		{"no limit", -1, os.Interrupt, time.Hour, "signal INT @0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newFakeProcess(tt.delay, tt.sig)
				ctx, cancel := context.WithCancel(t.Context())
				p.c.watch(ctx)
				if tt.exit > 0 {
					go func() {
						time.Sleep(tt.exit)
						close(p.c.exited)
					}()
				}
				cancel()
				<-p.c.exited
				synctest.Wait()
				if got := p.got(); got != tt.want {
					t.Errorf("events %q, want %q", got, tt.want)
				}
				if err := p.c.Wait(); !errors.Is(err, context.Canceled) {
					t.Errorf("Wait = %v", err)
				}
			})
		})
	}
}

// TestWaitIODelay checks that Wait stops waiting for output after
// WaitDelay by closing the pipes.
func TestWaitIODelay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()
		c := &Cmd{delay: 2 * time.Second}
		c.forceClose = []io.Closer{pr}
		c.copyOut(func() error {
			_, err := io.Copy(io.Discard, pr)
			return err
		})
		start := time.Now()
		c.waitIO()
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("waited %v, want 2s", d)
		}
		c.ioWG.Wait()
		if c.ioErr == nil {
			t.Error("copier error not recorded")
		}

		// Without a limit, waitIO waits for the copiers.
		c = &Cmd{delay: -1}
		done := make(chan struct{})
		c.copyOut(func() error { <-done; return nil })
		go func() {
			time.Sleep(time.Hour)
			close(done)
		}()
		start = time.Now()
		c.waitIO()
		if d := time.Since(start); d != time.Hour {
			t.Errorf("waited %v, want 1h", d)
		}
	})
}

func TestTailBuffer(t *testing.T) {
	t.Parallel()
	b := &tailBuffer{max: 4}
	for _, s := range []string{"ab", "cdef", "g"} {
		if n, err := b.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatal(n, err)
		}
	}
	if got := b.String(); got != "defg" {
		t.Errorf("tail = %q", got)
	}
}

// uncomparable cannot be compared with ==: its field is a slice.
type uncomparable struct{ _ []byte }

func (u uncomparable) Write(p []byte) (int, error) { return len(p), nil }

func TestSameWriter(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tests := []struct {
		name string
		a, b io.Writer
		want bool
	}{
		{"nil", nil, nil, false},
		{"same", &buf, &buf, true},
		{"different", &buf, &bytes.Buffer{}, false},
		{"uncomparable", uncomparable{}, uncomparable{}, false},
	}
	for _, tt := range tests {
		if got := sameWriter(tt.a, tt.b); got != tt.want {
			t.Errorf("%s: %v", tt.name, got)
		}
	}
}

func TestStdinWriterCloseBeforeReady(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	sw := newStdinWriter(w)
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	sw.markReady() // closes the pipe now
	sw.markReady()
	if _, err := io.ReadAll(r); err != nil {
		t.Errorf("read after close: %v", err)
	}
	if _, err := sw.Write([]byte("x")); err == nil {
		t.Error("write after Close succeeded")
	}
	if err := sw.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestErrorsText(t *testing.T) {
	t.Parallel()
	te := &TransportError{Host: "ssh:box", Op: "start", Stderr: "warning\nssh: connect refused\n", Err: ErrAuth}
	if got := te.Error(); got != "hostexec: ssh:box: start: hostexec: authentication failed: ssh: connect refused" {
		t.Errorf("TransportError = %q", got)
	}
	if !errors.Is(te, ErrAuth) {
		t.Error("TransportError does not unwrap")
	}
	if got := (&TransportError{Host: "h", Op: "dial"}).Error(); got != "hostexec: h: dial" {
		t.Errorf("bare TransportError = %q", got)
	}
}

func TestTransportErrorUnwrap(t *testing.T) {
	t.Parallel()
	client := &ExitError{Code: 255}
	tests := []struct {
		name      string
		err       error
		is        []error
		isNot     []error
		exitError bool
	}{
		{"client exit", client, nil, []error{context.Canceled}, false},
		{"canceled client", fmt.Errorf("x: %w: %w", context.Canceled, client), []error{context.Canceled}, []error{context.DeadlineExceeded}, false},
		{"timed out client", fmt.Errorf("x: %w: %w", context.DeadlineExceeded, client), []error{context.DeadlineExceeded}, []error{context.Canceled}, false},
		{"auth", ErrAuth, []error{ErrAuth}, nil, false},
		{"start error", fmt.Errorf("ssh: %w", errClientNotFound), []error{errClientNotFound}, []error{ErrNotFound}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			te := &TransportError{Host: "ssh:box", Op: "start", Err: tt.err}
			if _, ok := errors.AsType[*ExitError](te); ok != tt.exitError {
				t.Errorf("errors.As ExitError = %v", ok)
			}
			for _, target := range tt.is {
				if !errors.Is(te, target) {
					t.Errorf("not %v", target)
				}
			}
			for _, target := range tt.isNot {
				if errors.Is(te, target) {
					t.Errorf("is %v", target)
				}
			}
			if !strings.Contains(te.Error(), tt.err.Error()) {
				t.Errorf("Error() = %q lacks %q", te.Error(), tt.err)
			}
		})
	}
}

func TestLastLines(t *testing.T) {
	t.Parallel()
	in := "tar: ./a/b: Cannot mkdir: Function not implemented\n\ntar: ./a/b/f: Cannot open\ntar: Error is not recoverable\ntar: Exiting with failure status\n"
	for n, want := range map[int]string{
		1: "tar: Exiting with failure status",
		3: "tar: ./a/b/f: Cannot open; tar: Error is not recoverable; tar: Exiting with failure status",
		9: "tar: ./a/b: Cannot mkdir: Function not implemented; tar: ./a/b/f: Cannot open; tar: Error is not recoverable; tar: Exiting with failure status",
	} {
		if got := lastLines(in, n); got != want {
			t.Errorf("lastLines(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestRedactRunArgs(t *testing.T) {
	t.Parallel()
	in := []string{"run", "-e", "TOKEN=secret", "--env", "A=b", "--env=C=d", "-eE=f", "-e", "KEEP", "-v", "/x:/y", "img"}
	want := []string{"run", "-e", "TOKEN=<redacted>", "--env", "A=<redacted>", "--env=C=<redacted>", "-eE=<redacted>", "-e", "KEEP", "-v", "/x:/y", "img"}
	got := redactRunArgs(in)
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("redactRunArgs = %q, want %q", got, want)
	}
	if in[2] != "TOKEN=secret" {
		t.Errorf("input modified: %q", in)
	}
}

func TestClosedErr(t *testing.T) {
	t.Parallel()
	err := closedErr(fmt.Errorf("read: %w", os.ErrClosed))
	if !errors.Is(err, net.ErrClosed) || !errors.Is(err, os.ErrClosed) {
		t.Errorf("closedErr = %v", err)
	}
	if !errors.Is(closedErr(io.EOF), io.EOF) || closedErr(nil) != nil {
		t.Error("closedErr changed an unrelated error")
	}
}

func TestToolCause(t *testing.T) {
	t.Parallel()
	ee := &ExitError{Code: 1}
	tests := []struct {
		msg  string
		want error
		perm bool
	}{
		{"", ee, false},
		{"mkdir: can't create directory '/x/y': Permission denied", syscall.EACCES, true},
		{"mktemp: failed to create file via template '/x/.hostexec.XXXXXXXXXX': Permission denied", syscall.EACCES, true},
		{"rm: cannot remove '/x/f': Operation not permitted", syscall.EPERM, true},
		{"mkdir: cannot create directory '/x': Permission denied (os error 13)", syscall.EACCES, true},
		{"short write", ee, false},
	}
	for _, tt := range tests {
		t.Run(tt.msg, func(t *testing.T) {
			t.Parallel()
			err := toolCause(tt.msg, ee)
			if !errors.Is(err, tt.want) || errors.Is(err, fs.ErrPermission) != tt.perm {
				t.Errorf("toolCause = %v", err)
			}
			if tt.msg != "" && !strings.HasPrefix(err.Error(), tt.msg) {
				t.Errorf("Error() = %q", err)
			}
		})
	}
}
