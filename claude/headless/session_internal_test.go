package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// memProcess is an in-memory claude for timing tests: standard input
// never blocks, and signals behave like a real process's.
type memProcess struct {
	in       *memStdin
	out      io.Writer
	ignoreTE bool

	mu      sync.Mutex
	signals []string
	exited  chan struct{}
	err     error
}

// memStdin collects lines written to standard input.
type memStdin struct {
	lines  chan []byte
	closed chan struct{}
	once   sync.Once
}

func (w *memStdin) Write(p []byte) (int, error) {
	select {
	case <-w.closed:
		return 0, os.ErrClosed
	default:
	}
	w.lines <- bytes.Clone(p)
	return len(p), nil
}

func (w *memStdin) Close() error {
	w.once.Do(func() { close(w.closed) })
	return nil
}

func (p *memProcess) stdin() io.WriteCloser { return p.in }

func (p *memProcess) signal(_ context.Context, sig os.Signal) error {
	p.mu.Lock()
	select {
	case <-p.exited:
		p.mu.Unlock()
		return os.ErrProcessDone
	default:
	}
	p.signals = append(p.signals, sig.String())
	p.mu.Unlock()
	if sig == syscall.SIGTERM && !p.ignoreTE {
		p.exit(&hostexec.ExitError{Code: 143, Signal: "TERM"})
	}
	return nil
}

func (p *memProcess) wait() error {
	<-p.exited
	return p.err
}

func (p *memProcess) exit(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.exited:
	default:
		p.err = err
		close(p.exited)
	}
}

// emit writes a line of output.
func (p *memProcess) emit(line string) { _, _ = io.WriteString(p.out, line+"\n") }

// behavior is what the in-memory CLI does with its input.
type behavior struct {
	answerInterrupt bool // reply to interrupt and end the turn
	exitOnEOF       bool // exit 0 when input closes
	ignoreTERM      bool
}

// memStart returns a startFunc for an in-memory CLI with behavior b, and
// a channel that receives the process.
func memStart(b behavior) (startFunc, chan *memProcess) {
	procs := make(chan *memProcess, 1)
	return func(ctx context.Context, _ *hostexec.Host, sp procSpec) (process, error) {
		p := &memProcess{
			in:       &memStdin{lines: make(chan []byte, 100), closed: make(chan struct{})},
			out:      sp.stdout,
			ignoreTE: b.ignoreTERM,
			exited:   make(chan struct{}),
		}
		go func() {
			select {
			case <-ctx.Done():
				p.mu.Lock()
				p.signals = append(p.signals, "killed")
				p.mu.Unlock()
				p.exit(&hostexec.ExitError{Code: 137, Signal: "KILL"})
			case <-p.exited:
			}
		}()
		go p.serve(b)
		procs <- p
		return p, nil
	}, procs
}

// serve plays the CLI.
func (p *memProcess) serve(b behavior) {
	for {
		select {
		case <-p.exited:
			return
		case <-p.in.closed:
			if b.exitOnEOF {
				p.exit(nil)
			}
			return
		case line := <-p.in.lines:
			var m struct {
				Type      string `json:"type"`
				RequestID string `json:"request_id"`
				Request   struct {
					Subtype string `json:"subtype"`
				} `json:"request"`
			}
			_ = json.Unmarshal(line, &m)
			switch {
			case m.Type == "control_request" && m.Request.Subtype == "initialize":
				p.emit(`{"type":"control_response","response":{"subtype":"success","request_id":"` + m.RequestID + `","response":{}}}`)
			case m.Type == "control_request" && m.Request.Subtype == "interrupt" && b.answerInterrupt:
				p.emit(`{"type":"control_response","response":{"subtype":"success","request_id":"` + m.RequestID + `","response":{}}}`)
				p.emit(`{"type":"result","subtype":"error_during_execution","is_error":true}`)
			case m.Type == "user":
				p.emit(`{"type":"system","subtype":"init","session_id":"s"}`)
			}
		}
	}
}

func TestShutdownTiming(t *testing.T) {
	t.Parallel()
	const grace = 5 * time.Second
	tests := []struct {
		name    string
		b       behavior
		elapsed time.Duration
		signals []string
	}{
		{"interrupt answered", behavior{answerInterrupt: true, exitOnEOF: true}, 0, nil},
		{"exits on EOF", behavior{exitOnEOF: true}, grace, nil},
		{"needs SIGTERM", behavior{}, 2 * grace, []string{"terminated"}},
		{"needs SIGKILL", behavior{ignoreTERM: true}, 3 * grace, []string{"terminated", "killed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start, procs := memStart(tt.b)
				c := New(func(c *config) { c.start = start })
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var last error
				var began time.Time
				for m, err := range c.Query(ctx, "hi") {
					if m != nil && began.IsZero() {
						began = time.Now()
						cancel()
					}
					last = err
				}
				if !errors.Is(last, context.Canceled) {
					t.Fatalf("last error = %v, want context.Canceled", last)
				}
				if got := time.Since(began); got != tt.elapsed {
					t.Errorf("shutdown took %v, want %v", got, tt.elapsed)
				}
				p := <-procs
				if !slices.Equal(p.signals, tt.signals) {
					t.Errorf("signals = %q, want %q", p.signals, tt.signals)
				}
			})
		})
	}
}

func TestCloseTiming(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start, procs := memStart(behavior{})
		c := New(func(c *config) { c.start = start }, WithShutdownGrace(time.Second))
		s, err := c.start(t.Context(), nil, false)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if err := s.Close(); err != nil {
			t.Fatalf("Close = %v; an exit by Close's own SIGTERM is not an error", err)
		}
		if got := time.Since(began); got != time.Second {
			t.Errorf("Close took %v, want 1s", got)
		}
		if err := s.Close(); err != nil {
			t.Errorf("second Close = %v", err)
		}
		if p := <-procs; !slices.Equal(p.signals, []string{"terminated"}) {
			t.Errorf("signals = %q", p.signals)
		}
	})
}

// brokenProcess stops reading its input at once and exits a second later
// with a reason on standard error, like a CLI rejecting a flag.
type brokenProcess struct{ exited chan struct{} }

func (brokenProcess) Write([]byte) (int, error)               { return 0, syscall.EPIPE }
func (brokenProcess) Close() error                            { return nil }
func (p brokenProcess) stdin() io.WriteCloser                 { return p }
func (brokenProcess) signal(context.Context, os.Signal) error { return nil }
func (p brokenProcess) wait() error                           { <-p.exited; return &hostexec.ExitError{Code: 1} }

// A write that fails because the CLI already quit must not hide why it
// quit: the exit status wins over the broken pipe, even when it arrives
// after the write failed.
func TestExitAfterBrokenInput(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := func(_ context.Context, _ *hostexec.Host, sp procSpec) (process, error) {
			p := brokenProcess{exited: make(chan struct{})}
			go func() {
				time.Sleep(time.Second)
				_, _ = io.WriteString(sp.stderr, "error: unknown option '--frob'\n")
				close(p.exited)
			}()
			return p, nil
		}
		c := New(func(c *config) { c.start = start })
		var last error
		for _, err := range c.Query(t.Context(), "hi") {
			last = err
		}
		if !errors.Is(last, ErrUnsupportedFlag) {
			t.Fatalf("error = %v, want ErrUnsupportedFlag", last)
		}
	})
}
