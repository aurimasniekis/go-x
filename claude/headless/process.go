package headless

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// procSpec describes the claude process to start.
type procSpec struct {
	cmd    Command
	stdout io.Writer
	stderr io.Writer
	grace  time.Duration
}

// process is a started claude process.
type process interface {
	// stdin returns the process's standard input; closing it sends EOF.
	stdin() io.WriteCloser
	// signal sends sig to the process group.
	signal(ctx context.Context, sig os.Signal) error
	// wait waits for the process to exit and its output to be copied.
	wait() error
}

// startFunc starts a process whose lifetime ctx bounds: when ctx is done,
// the process group gets SIGKILL. Tests replace it.
type startFunc func(ctx context.Context, h *hostexec.Host, sp procSpec) (process, error)

// hostProcess is a process run by hostexec.
type hostProcess struct {
	cmd *hostexec.Cmd
	in  io.WriteCloser
}

// startHost starts the process through hostexec.
func startHost(ctx context.Context, h *hostexec.Host, sp procSpec) (process, error) {
	if h == nil {
		h = hostexec.Local()
	}
	cmd := h.Command(sp.cmd.Path, sp.cmd.Args...)
	cmd.Env = sp.cmd.Env
	cmd.Unset = sp.cmd.Unset
	cmd.Dir = sp.cmd.Dir
	cmd.Stdout = sp.stdout
	cmd.Stderr = sp.stderr
	cmd.CancelSignal = syscall.SIGKILL
	cmd.WaitDelay = sp.grace
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("headless: %w", err)
	}
	if err := cmd.Start(ctx); err != nil {
		return nil, startError(err)
	}
	return &hostProcess{cmd: cmd, in: in}, nil
}

func (p *hostProcess) stdin() io.WriteCloser { return p.in }

func (p *hostProcess) signal(ctx context.Context, sig os.Signal) error {
	return p.cmd.Signal(ctx, sig)
}

func (p *hostProcess) wait() error { return p.cmd.Wait() }

// startError maps an error from starting claude.
func startError(err error) error {
	if errors.Is(err, hostexec.ErrNotFound) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return fmt.Errorf("headless: start claude: %w", err)
}

// exitError maps the error of a finished process, with the end of its
// standard error.
func exitError(err error, stderr string) error {
	if err == nil {
		return nil
	}
	if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
		return &ExitError{Code: ee.Code, Signal: ee.Signal, Stderr: stderr}
	}
	return fmt.Errorf("headless: claude: %w", err)
}

// stderrTail is the end of the process's standard error that ExitError
// keeps.
const stderrTail = 8 << 10

// lineWriter receives standard error: it keeps the last stderrTail bytes
// and passes complete lines to fn. It is safe for concurrent use.
type lineWriter struct {
	fn func(string)

	mu      sync.Mutex
	tail    []byte
	partial []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tail = append(w.tail, p...)
	if over := len(w.tail) - stderrTail; over > 0 {
		w.tail = append(w.tail[:0], w.tail[over:]...)
	}
	if w.fn == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	rest := w.partial
	for {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			break
		}
		w.fn(strings.TrimSuffix(string(rest[:i]), "\r"))
		rest = rest[i+1:]
	}
	// Move the unterminated end to the front once per write, not per line.
	w.partial = append(w.partial[:0], rest...)
	if len(w.partial) > stderrTail {
		w.fn(string(w.partial))
		w.partial = nil
	}
	return len(p), nil
}

// flush passes a final unterminated line to fn.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fn != nil && len(w.partial) > 0 {
		w.fn(string(w.partial))
	}
	w.partial = nil
}

// String returns the kept end of standard error.
func (w *lineWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.tail)
}
