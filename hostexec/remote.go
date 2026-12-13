package hostexec

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
)

// startRemote runs the program through the driver's transport: a local
// ssh or engine client (or a Cmd on the engine's own Host) that runs the
// bootstrap on the target. The framed script goes to the transport's
// stdin, followed by the caller's input. The transport's stdout and
// stderr are demultiplexed: everything before the marker is dropped from
// stdout and kept from stderr for diagnosis.
func (c *Cmd) startRemote(ctx, life context.Context, p prepared) error {
	h := c.host
	t, err := h.drv.transport(ctx)
	if err != nil {
		return err
	}
	marker := rand.Text()
	framed := script.Build(script.Spec{Marker: marker, Dir: p.dir, Unset: p.unset, Env: p.env, Args: p.args})

	inR, inW := c.stdinOther, (*os.File)(nil)
	if c.stdinUser != nil {
		inW = c.stdinUser.f
	} else {
		if inR, inW, err = os.Pipe(); err != nil {
			return fmt.Errorf("hostexec: stdin: %w", err)
		}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return fmt.Errorf("hostexec: stdout: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return fmt.Errorf("hostexec: stderr: %w", err)
	}
	t.Stdin, t.Stdout, t.Stderr = inR, outW, errW
	t.WaitDelay = c.WaitDelay

	h.debug(ctx, "hostexec: start",
		slog.Any("transport", t.Args), slog.Any("args", p.args),
		slog.Any("env", envNames(p.env)), slog.Any("unset", p.unset))
	tctx, tcancel := context.WithCancel(context.WithoutCancel(life))
	if err := t.start(ctx, tctx); err != nil {
		tcancel()
		closeAll(inR, inW, outR, outW, errR, errW)
		return h.transportStartErr(t, err)
	}

	// Feed the script, then the caller's input. The input is read only
	// once the program has started (started receives true), so a failed
	// Start never consumes the caller's Stdin. The wrapper reads exactly
	// the script, so holding the input back until then cannot stall it.
	stdin := c.Stdin
	pipe := c.stdinUser
	started := make(chan bool, 1)
	go func() {
		_, werr := inW.Write(framed)
		if pipe != nil {
			pipe.markReady()
			return
		}
		if werr == nil && stdin != nil && <-started {
			_, _ = io.Copy(inW, stdin)
		}
		_ = inW.Close()
	}()

	outDst, errDst := remoteDest(c.Stdout, c.outOther), remoteDest(c.Stderr, c.errOther)
	if sameWriter(c.Stdout, c.Stderr) {
		lw := &lockedWriter{w: c.Stdout}
		outDst, errDst = lw, lw
	}
	outOther, errOther := c.outOther, c.errOther
	c.copyOut(func() error {
		_, err := script.SkipToMarker(outDst, outR, marker)
		closeAll(outOther)
		return err
	})
	pre := &tailBuffer{max: outputLimit}
	statusCh := make(chan string, 1)
	c.copyOut(func() error {
		status, rest, err := script.ReadStatus(errR, marker, pre)
		statusCh <- status
		if err == nil && strings.HasPrefix(status, "pid ") {
			err = script.Forward(errDst, rest, errR)
		}
		closeAll(errOther)
		return err
	})
	c.forceClose = append(c.forceClose, outR, errR)
	c.afterWait = append(c.afterWait, outR, errR)
	if pipe != nil {
		c.afterWait = append(c.afterWait, pipe)
	} else {
		c.afterWait = append(c.afterWait, inW)
	}
	for _, f := range []*os.File{c.outUser, c.errUser} {
		if f != nil {
			c.forceClose = append(c.forceClose, f)
			c.afterWait = append(c.afterWait, f)
		}
	}

	var terr error
	tdone := make(chan struct{})
	go func() {
		terr = t.Wait()
		closeAll(inR, outW, errW)
		close(tdone)
	}()

	var status string
	select {
	case status = <-statusCh:
	case <-tdone:
		status = c.awaitStatus(statusCh, errR)
	case <-ctx.Done():
		started <- false
		tcancel()
		<-tdone
		// The program may have started before the transport died, and
		// killing the client does not stop it on the target.
		if pidText, ok := strings.CutPrefix(c.awaitStatus(statusCh, errR), "pid "); ok {
			if pid, perr := strconv.Atoi(pidText); perr == nil && pid > 0 {
				kctx, kcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				_ = h.remoteKill(kctx, "KILL", pid)
				kcancel()
			}
		}
		c.abandon()
		return fmt.Errorf("hostexec: start on %s: %w", h, ctx.Err())
	}

	if pidText, ok := strings.CutPrefix(status, "pid "); ok {
		pid, err := strconv.Atoi(pidText)
		if err == nil && pid > 0 {
			c.signalFn = func(ctx context.Context, name string, _ os.Signal) error {
				return h.remoteKill(ctx, name, pid)
			}
			c.killFn = tcancel
			started <- true
			go func() {
				<-tdone
				c.exitErr = h.remoteExitErr(terr)
				close(c.exited)
			}()
			return nil
		}
	}

	// The program did not start: the wrapper failed or the transport did.
	started <- false
	<-tdone
	tcancel()
	c.abandon()
	switch status {
	case "notfound":
		return fmt.Errorf("hostexec: start %q on %s: %w", p.args[0], h, ErrNotFound)
	case "nodir":
		return &fs.PathError{Op: "chdir", Path: p.dir, Err: fs.ErrNotExist}
	case "chdir":
		return &fs.PathError{Op: "chdir", Path: p.dir, Err: fs.ErrPermission}
	}
	if te, ok := errors.AsType[*TransportError](terr); ok {
		return te
	}
	stderr := pre.String()
	cause := h.drv.classify(stderr)
	if cause == nil {
		cause = terr
	}
	if cause == nil {
		cause = errNoStatus
	}
	return &TransportError{Host: h.String(), Op: "start", Stderr: stderr, Err: cause}
}

var (
	errNoStatus       = errors.New("hostexec: the target did not run the wrapper")
	errClientNotFound = errors.New("hostexec: client program not found")
)

// transportStartErr reports that the client itself could not start. A
// missing client must not look like a missing program, so ErrNotFound is
// replaced.
func (h *Host) transportStartErr(t *Cmd, err error) error {
	if te, ok := errors.AsType[*TransportError](err); ok {
		return te
	}
	if errors.Is(err, ErrNotFound) {
		err = fmt.Errorf("%s: %w", t.Args[0], errClientNotFound)
	}
	return &TransportError{Host: h.String(), Op: "start", Err: err}
}

// awaitStatus waits for the stderr reader's status once the transport has
// exited. Something else may still hold the stderr pipe open, so it waits
// at most WaitDelay before closing the read end.
func (c *Cmd) awaitStatus(statusCh <-chan string, errR *os.File) string {
	if c.delay < 0 {
		return <-statusCh
	}
	timer := time.NewTimer(c.delay)
	defer timer.Stop()
	select {
	case s := <-statusCh:
		return s
	case <-timer.C:
		_ = errR.Close()
		return <-statusCh
	}
}

// abandon releases everything after a failed start.
func (c *Cmd) abandon() {
	c.waitIO()
	for _, f := range c.afterWait {
		_ = f.Close()
	}
	c.afterWait, c.forceClose = nil, nil
}

// remoteExitErr converts the transport's result into the program's: the
// wrapper exec's the program, so the client's exit status is the
// program's.
func (h *Host) remoteExitErr(terr error) error {
	if terr == nil {
		return nil
	}
	if ee, ok := errors.AsType[*ExitError](terr); ok && ee.Signal == "" {
		return &ExitError{Code: ee.Code}
	}
	if te, ok := errors.AsType[*TransportError](terr); ok {
		return te
	}
	return &TransportError{Host: h.String(), Op: "wait", Err: terr}
}

// remoteKill sends the signal name to the process group pid on the
// target, or to the process alone. The kill script exits 0 or
// [script.ExitNotExist] by itself, so any other failure of the command,
// short of ctx ending or the Host closing, means the target could not be
// reached: it becomes a *TransportError with Op "signal".
func (h *Host) remoteKill(ctx context.Context, name string, pid int) error {
	cmd := h.Command("/bin/sh", "-c", script.Kill, "hostexec", name, strconv.Itoa(pid))
	cmd.WaitDelay = time.Second
	cmd.cancelLocally = true
	_, err := cmd.Output(ctx)
	if err == nil {
		return nil
	}
	if ee, ok := errors.AsType[*ExitError](err); ok && ee.Code == script.ExitNotExist {
		return os.ErrProcessDone
	}
	if ctx.Err() != nil || errors.Is(err, ErrClosed) {
		return fmt.Errorf("hostexec: signal %s: %w", name, err)
	}
	if te, ok := errors.AsType[*TransportError](err); ok {
		return &TransportError{Host: te.Host, Op: "signal", Stderr: te.Stderr, Err: te.Err}
	}
	te := &TransportError{Host: h.String(), Op: "signal", Err: err}
	if ee, ok := errors.AsType[*ExitError](err); ok {
		te.Stderr = string(ee.Stderr)
	}
	return te
}

// remoteDest returns where one demultiplexed output stream goes.
func remoteDest(w io.Writer, other *os.File) io.Writer {
	switch {
	case other != nil:
		return other
	case w == nil:
		return io.Discard
	}
	return w
}

func closeAll(fs ...*os.File) {
	for _, f := range fs {
		if f != nil {
			_ = f.Close()
		}
	}
}
