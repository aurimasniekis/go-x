package hostexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/hostexec/internal/shquote"
)

// DefaultWaitDelay is the [Cmd.WaitDelay] used when the field is zero.
const DefaultWaitDelay = 10 * time.Second

// outputLimit bounds the stderr kept for errors.
const outputLimit = 64 << 10

// Cmd is a program prepared or running on a Host, modeled on
// [os/exec.Cmd]. Create it with [Host.Command]; a zero Cmd fails in Start.
// Set its fields before Start. A Cmd cannot be reused.
//
// [Cmd.Signal] may be called concurrently with [Cmd.Wait]; the other
// methods are not safe for concurrent use.
type Cmd struct {
	// Args holds the program and its arguments. Args[0] is looked up in
	// the target's PATH unless it contains a slash; it must not start
	// with '-'. Arguments are visible to other users of the target (ps):
	// never pass secrets as arguments, use Env.
	Args []string

	// Env lists "NAME=value" entries added to the environment the program
	// inherits on the target, after the Host's [WithEnv] entries; a later
	// entry wins over an earlier one with the same name. Names match
	// [A-Za-z_][A-Za-z0-9_]* and must not start with "_hx_". Values never
	// appear on any command line: over SSH and into containers they
	// travel on the transport's stdin.
	Env []string

	// Unset names variables to remove from the inherited environment
	// before Env is applied, in addition to the Host's [WithUnset] names.
	// Names are exact; there are no patterns.
	Unset []string

	// Dir is the working directory, an absolute path on the target. If
	// empty, the Host's [WithDir] applies, else the backend's default.
	Dir string

	// Stdin is the program's standard input. Nil means empty input. If it
	// is not an *os.File, a goroutine copies it once the program has
	// started, and Wait does not wait for that copy to finish. If Start
	// fails, Stdin is not read.
	Stdin io.Reader

	// Stdout and Stderr receive the program's output. Nil discards it. If
	// both are the same writer, it receives both streams, but at most one
	// Write runs at a time. No Write happens after Wait, or a failed
	// Start, returns. Remote programs' output passes through this
	// process, so a writer that blocks stalls the program.
	Stdout io.Writer
	Stderr io.Writer

	// CancelSignal is sent to the program's process group when the
	// context passed to Start is done before the program exits. Nil means
	// os.Kill (SIGKILL). It must be one of the signals [Cmd.Signal]
	// supports.
	CancelSignal os.Signal

	// WaitDelay bounds two waits. After cancellation, if the program has
	// not exited WaitDelay after CancelSignal was sent, the local process
	// is killed: the program itself, or the ssh or engine client for
	// remote targets. After the program exits, Wait waits at most
	// WaitDelay for its output to drain (children that inherited the
	// output can keep it open), then closes the pipes. Zero means
	// [DefaultWaitDelay]; a negative value means no limit.
	WaitDelay time.Duration

	host *Host

	// cancelLocally makes cancellation kill the local process at once
	// instead of signaling the program on the target. Commands that
	// deliver signals use it, so canceling one never starts another.
	cancelLocally bool

	// Pipes requested before Start: the caller's end and the other end.
	stdinUser  *stdinWriter
	stdinOther *os.File
	outUser    *os.File
	outOther   *os.File
	errUser    *os.File
	errOther   *os.File

	started bool
	waited  bool

	// Set by Start.
	exited     chan struct{} // closed once the process has exited; exitErr is then set
	watched    chan struct{} // closed once the cancellation watcher and its signal are done
	exitErr    error
	signalFn   func(ctx context.Context, name string, sig os.Signal) error
	killFn     func()
	delay      time.Duration // resolved WaitDelay; negative means no limit
	ioWG       sync.WaitGroup
	forceClose []io.Closer // closed when output does not drain in time
	afterWait  []io.Closer // closed when Wait returns

	mu     sync.Mutex
	ctxErr error // why the program was canceled
	ioErr  error // first failure copying output
}

// String returns the arguments, quoted for a POSIX shell where needed.
// It never includes the environment.
func (c *Cmd) String() string {
	return shquote.Join(c.Args)
}

// StdinPipe returns a pipe connected to the program's standard input.
// Wait closes it after the program exits; closing it earlier sends EOF.
// It must be called before Start, with Stdin unset.
func (c *Cmd) StdinPipe() (io.WriteCloser, error) {
	if c.started {
		return nil, errPipeAfterStart
	}
	if c.Stdin != nil || c.stdinUser != nil {
		return nil, errPipeTwice
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("hostexec: stdin pipe: %w", err)
	}
	c.stdinOther = r
	c.stdinUser = newStdinWriter(w)
	return c.stdinUser, nil
}

// StdoutPipe returns a pipe connected to the program's standard output.
// Wait closes it after the program exits, so read to EOF before calling
// Wait. It must be called before Start, with Stdout unset.
func (c *Cmd) StdoutPipe() (io.ReadCloser, error) {
	if c.started {
		return nil, errPipeAfterStart
	}
	if c.Stdout != nil || c.outUser != nil {
		return nil, errPipeTwice
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("hostexec: stdout pipe: %w", err)
	}
	c.outUser, c.outOther = r, w
	return r, nil
}

// StderrPipe is like [Cmd.StdoutPipe] for standard error.
func (c *Cmd) StderrPipe() (io.ReadCloser, error) {
	if c.started {
		return nil, errPipeAfterStart
	}
	if c.Stderr != nil || c.errUser != nil {
		return nil, errPipeTwice
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("hostexec: stderr pipe: %w", err)
	}
	c.errUser, c.errOther = r, w
	return r, nil
}

// Start starts the program and returns once it is running. ctx bounds
// the program's whole lifetime, as with [os/exec.CommandContext]: when it
// is done, CancelSignal goes to the program's process group and, after
// WaitDelay, the local process is killed.
//
// On SSH and container targets Start waits until the program has been
// exec'd on the target, so it reports a missing program or directory
// itself. Errors wrap [ErrNotFound], [ErrClosed], [fs.ErrNotExist] (Dir is
// missing), [fs.ErrInvalid] (empty Args, Args[0] starting with '-', a NUL
// byte, a bad variable name or a relative Dir), [errors.ErrUnsupported]
// (on platforms other than Unix, or an unsupported CancelSignal) or are a
// [*TransportError].
func (c *Cmd) Start(ctx context.Context) error {
	return c.start(ctx, ctx)
}

// start starts the program. startCtx bounds the start itself; life bounds
// the program's lifetime.
func (c *Cmd) start(startCtx, life context.Context) error {
	if c.host == nil {
		return errNoHost
	}
	if c.started {
		return errStarted
	}
	c.started = true
	err := c.startErr(startCtx)
	if err == nil {
		var p prepared
		p, err = c.prepare()
		if err == nil {
			c.exited = make(chan struct{})
			if c.host.drv == nil {
				err = c.startLocal(startCtx, p)
			} else {
				err = c.startRemote(startCtx, life, p)
			}
		}
	}
	if err != nil {
		c.closePipes()
		for _, f := range slices.Concat(c.forceClose, c.afterWait) {
			_ = f.Close()
		}
		// No copier may touch the caller's writers once Start returns.
		// The backends join or never start theirs on failure; this keeps
		// that true whatever path failed.
		c.ioWG.Wait()
		c.exited = nil
		return err
	}
	c.watch(life)
	return nil
}

// startErr reports why nothing can start.
func (c *Cmd) startErr(ctx context.Context) error {
	if !supported {
		return fmt.Errorf("hostexec: run programs on this platform: %w", errors.ErrUnsupported)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("hostexec: start %s: %w", c.host, err)
	}
	if c.CancelSignal != nil {
		if _, ok := signalName(c.CancelSignal); !ok {
			return fmt.Errorf("hostexec: cancel signal %v: %w", c.CancelSignal, errors.ErrUnsupported)
		}
	}
	switch {
	case c.WaitDelay == 0:
		c.delay = DefaultWaitDelay
	case c.WaitDelay < 0:
		c.delay = -1
	default:
		c.delay = c.WaitDelay
	}
	return c.host.checkOpen()
}

// closePipes closes every pipe end the Cmd created; used when Start fails.
func (c *Cmd) closePipes() {
	if c.stdinUser != nil {
		c.stdinUser.markReady()
		_ = c.stdinUser.Close()
	}
	for _, f := range []*os.File{c.stdinOther, c.outUser, c.outOther, c.errUser, c.errOther} {
		if f != nil {
			_ = f.Close()
		}
	}
}

// watch cancels the program when life is done before it exits. Wait
// waits for the watcher, and so for the signal it sends: on remote
// targets that is a program of its own, which must not outlive Wait.
func (c *Cmd) watch(life context.Context) {
	done := life.Done()
	if done == nil {
		return
	}
	c.watched = make(chan struct{})
	go func() {
		defer close(c.watched)
		select {
		case <-c.exited:
			return
		case <-done:
		}
		c.mu.Lock()
		c.ctxErr = life.Err()
		c.mu.Unlock()

		if c.cancelLocally {
			c.killFn()
			return
		}
		sig := c.CancelSignal
		if sig == nil {
			sig = os.Kill
		}
		name, _ := signalName(sig)
		// The signal is canceled once the program exits; with a
		// WaitDelay limit it gets at most WaitDelay.
		sctx, cancel := c.untilExit(context.WithoutCancel(life))
		signaled := make(chan struct{})
		go func() {
			defer close(signaled)
			defer cancel()
			_ = c.signalFn(sctx, name, sig)
		}()
		defer func() { <-signaled }()
		if c.delay < 0 {
			return
		}
		timer := time.NewTimer(c.delay)
		defer timer.Stop()
		select {
		case <-c.exited:
		case <-timer.C:
			c.killFn()
		}
	}()
}

// untilExit returns a context that ends when the program exits or, with a
// WaitDelay limit, after WaitDelay.
func (c *Cmd) untilExit(parent context.Context) (context.Context, context.CancelFunc) {
	var ctx context.Context
	var cancel context.CancelFunc
	if c.delay >= 0 {
		ctx, cancel = context.WithTimeout(parent, c.delay)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	go func() {
		select {
		case <-c.exited:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// Wait waits for the program to exit and its output to be copied, then
// releases the Cmd's resources. After cancellation it also waits for the
// delivery of CancelSignal to end, so that no process the Cmd started,
// such as the kill(1) command it runs on remote targets, outlives it.
//
// It returns nil if the program exited with status 0, and an [*ExitError]
// if it exited otherwise. On remote targets the exit status is that of
// the ssh or engine client, which passes the program's on: over SSH a
// connection that breaks while the program runs (keepalives time out,
// the server goes away, [Host.Close] stops the shared connection) is
// therefore an [*ExitError] with Code 255, the same code OpenSSH uses for
// a program killed by a signal. In a container whose engine stops it, the
// program is killed and the status is usually 137. Wait returns a
// [*TransportError] with Op "wait" only when the client itself ended
// abnormally, killed by a signal. A [*TransportError] never matches an
// [*ExitError] in [errors.As]. If Start's context ended the program, the
// error wraps the context's error too.
func (c *Cmd) Wait() error {
	if !c.started || c.exited == nil {
		return errNotStarted
	}
	if c.waited {
		return errWaited
	}
	c.waited = true
	<-c.exited
	c.waitIO()
	if c.watched != nil {
		<-c.watched
	}
	for _, f := range c.afterWait {
		_ = f.Close()
	}
	return c.result()
}

// waitIO waits for the output copiers, at most WaitDelay.
func (c *Cmd) waitIO() {
	done := make(chan struct{})
	go func() {
		c.ioWG.Wait()
		close(done)
	}()
	if c.delay < 0 {
		<-done
		return
	}
	timer := time.NewTimer(c.delay)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		// Children still hold the output open. Closing our ends makes
		// the copiers stop, as with os/exec; a caller's Write that
		// never returns still blocks Wait.
		for _, f := range c.forceClose {
			_ = f.Close()
		}
		<-done
	}
}

func (c *Cmd) result() error {
	c.mu.Lock()
	ctxErr, ioErr := c.ctxErr, c.ioErr
	c.mu.Unlock()
	err := c.exitErr
	switch {
	case ctxErr != nil && err != nil:
		return fmt.Errorf("hostexec: %s: %w: %w", c.host, ctxErr, err)
	case ctxErr != nil:
		return fmt.Errorf("hostexec: %s: %w", c.host, ctxErr)
	case err == nil && ioErr != nil:
		return fmt.Errorf("hostexec: copy output: %w", ioErr)
	}
	return err
}

// copyOut runs fn in a goroutine tracked by Wait and records its error.
func (c *Cmd) copyOut(fn func() error) {
	c.ioWG.Go(func() {
		if err := fn(); err != nil && !errors.Is(err, os.ErrClosed) {
			c.mu.Lock()
			if c.ioErr == nil {
				c.ioErr = err
			}
			c.mu.Unlock()
		}
	})
}

// Run starts the program and waits for it, like Start followed by Wait.
func (c *Cmd) Run(ctx context.Context) error {
	if err := c.Start(ctx); err != nil {
		return err
	}
	return c.Wait()
}

// Output runs the program and returns its standard output. Stdout must be
// unset. If Stderr is unset, the end of standard error is kept in the
// [*ExitError] on failure.
func (c *Cmd) Output(ctx context.Context) ([]byte, error) {
	if c.Stdout != nil || c.outUser != nil {
		return nil, errOutputSet
	}
	var stdout bytes.Buffer
	c.Stdout = &stdout
	var stderr *tailBuffer
	if c.Stderr == nil && c.errUser == nil {
		stderr = &tailBuffer{max: outputLimit}
		c.Stderr = stderr
	}
	err := c.Run(ctx)
	if ee, ok := errors.AsType[*ExitError](err); ok && stderr != nil {
		ee.Stderr = stderr.Bytes()
	}
	return stdout.Bytes(), err
}

// CombinedOutput runs the program and returns its standard output and
// standard error together. Stdout and Stderr must be unset.
func (c *Cmd) CombinedOutput(ctx context.Context) ([]byte, error) {
	if c.Stdout != nil || c.outUser != nil {
		return nil, errOutputSet
	}
	if c.Stderr != nil || c.errUser != nil {
		return nil, errStderrSet
	}
	var b lockedBuffer
	c.Stdout, c.Stderr = &b, &b
	err := c.Run(ctx)
	return b.Bytes(), err
}

// Signal sends sig to the program's process group on the target, falling
// back to the program alone where it leads no group. Supported signals
// are SIGHUP, SIGINT, SIGQUIT, SIGKILL, SIGUSR1, SIGUSR2 and SIGTERM;
// others return [errors.ErrUnsupported]. Once the program has exited it
// returns [os.ErrProcessDone]. On remote targets it runs kill(1) there,
// bounded by ctx, and needs a working connection: if the target cannot be
// reached it returns a [*TransportError] with Op "signal", and if ctx
// ends first an error wrapping ctx's error.
//
// Signaling by PID can reach an unrelated process if the program has
// exited and its PID was reused before Wait noticed; the window is small
// but real.
func (c *Cmd) Signal(ctx context.Context, sig os.Signal) error {
	name, ok := signalName(sig)
	if !ok {
		return fmt.Errorf("hostexec: signal %v: %w", sig, errors.ErrUnsupported)
	}
	if !c.started || c.exited == nil || c.signalFn == nil {
		return errNotStarted
	}
	select {
	case <-c.exited:
		return os.ErrProcessDone
	default:
	}
	return c.signalFn(ctx, name, sig)
}

// stdinWriter is the caller's end of StdinPipe. On remote targets the
// bootstrap script goes into the pipe first; writes wait until it has.
type stdinWriter struct {
	f     *os.File
	ready chan struct{}

	mu       sync.Mutex
	isReady  bool
	closed   bool
	closeErr error
}

func newStdinWriter(f *os.File) *stdinWriter {
	return &stdinWriter{f: f, ready: make(chan struct{})}
}

// markReady lets writes through. It is idempotent.
func (w *stdinWriter) markReady() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isReady {
		return
	}
	w.isReady = true
	close(w.ready)
	if w.closed {
		w.closeErr = w.f.Close()
	}
}

func (w *stdinWriter) Write(p []byte) (int, error) {
	<-w.ready
	n, err := w.f.Write(p)
	if err != nil {
		return n, fmt.Errorf("hostexec: write stdin: %w", err)
	}
	return n, nil
}

// Close closes the pipe, sending EOF to the program. Before the bootstrap
// is written, it only marks the pipe to be closed right after it.
func (w *stdinWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if !w.isReady {
		return nil
	}
	if err := w.f.Close(); err != nil {
		return fmt.Errorf("hostexec: close stdin: %w", err)
	}
	return nil
}

// tailBuffer keeps the last max bytes written to it. It is safe for
// concurrent use.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

// Bytes returns a copy of the kept bytes.
func (b *tailBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf)
}

func (b *tailBuffer) String() string { return string(b.Bytes()) }

// lockedBuffer is a bytes.Buffer safe for concurrent writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	return n, err //nolint:wrapcheck // bytes.Buffer.Write never fails
}

// Bytes returns a copy of the content.
func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// lockedWriter serializes writes to w.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.w.Write(p)
	return n, err //nolint:wrapcheck // passes the caller's own writer error through
}

// sameWriter reports whether a and b are the same non-nil writer.
func sameWriter(a, b io.Writer) (same bool) {
	if a == nil || b == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			same = false // incomparable dynamic types
		}
	}()
	return a == b
}
