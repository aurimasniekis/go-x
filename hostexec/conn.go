package hostexec

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

// Conn is a [net.Conn] over the standard input and output of a bridge
// program: one started by [Host.DialCommand], or ssh -W for
// [Host.DialUnix] over SSH. Reads return the program's output, writes go
// to its input. Deadlines work. The bridge's standard error is kept (the
// last 64 KiB) for the error that Close returns.
//
// A Conn is safe for one concurrent reader and one concurrent writer;
// Close may be called at any time.
type Conn struct {
	cmd       *Cmd
	r         *os.File
	w         *stdinWriter
	stderr    *tailBuffer
	host      string
	remote    string
	transport bool // the bridge is the ssh client itself

	closeOnce sync.Once
	closeErr  error
}

// Read reads the bridge's standard output. It returns io.EOF once the
// bridge has closed it.
func (c *Conn) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	return n, closedErr(err)
}

// Write writes to the bridge's standard input.
func (c *Conn) Write(b []byte) (int, error) {
	<-c.w.ready
	n, err := c.w.f.Write(b)
	return n, closedErr(err)
}

// closedErr makes an error from a closed file also match [net.ErrClosed],
// which net/http and RPC code check for, besides [os.ErrClosed].
func closedErr(err error) error {
	if errors.Is(err, os.ErrClosed) && !errors.Is(err, net.ErrClosed) {
		return errors.Join(net.ErrClosed, err)
	}
	return err
}

// CloseWrite closes the bridge's standard input, so the far end reads
// EOF. Reads keep working.
func (c *Conn) CloseWrite() error {
	return c.w.Close()
}

// Close closes both directions, waits up to [DefaultWaitDelay] for the
// bridge to exit, then kills it. It returns the bridge's failure, if it
// failed on its own: a [*ExitError] with the end of its standard error,
// or a [*TransportError]. Later calls return the same result.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		_ = c.w.Close()
		_ = c.r.Close()
		done := make(chan error, 1)
		go func() { done <- c.cmd.Wait() }()
		timer := time.NewTimer(DefaultWaitDelay)
		defer timer.Stop()
		var err error
		select {
		case err = <-done:
		case <-timer.C:
			c.cmd.killFn()
			<-done //nolint:errcheck // the error of a process we killed is ours, not the bridge's
			return // killed by us: not the bridge's failure
		}
		c.closeErr = c.bridgeErr(err)
	})
	return c.closeErr
}

func (c *Conn) bridgeErr(err error) error {
	ee, ok := errors.AsType[*ExitError](err)
	if !ok {
		// A remote bridge's client that died of SIGPIPE: as below.
		if te, isTE := errors.AsType[*TransportError](err); isTE && te.Op == "wait" {
			if cee, isEE := errors.AsType[*ExitError](te.Err); isEE && cee.Signal == "PIPE" {
				return nil
			}
		}
		return err
	}
	if ee.Signal == "PIPE" {
		return nil // it wrote after Close closed the read side
	}
	if c.transport {
		// ssh -W exits non-zero for many reasons once both ends are
		// closed; only what it printed marks a real failure.
		stderr := c.stderr.String()
		if lastLine(stderr) == "" {
			return nil
		}
		return &TransportError{Host: c.host, Op: "dial", Stderr: stderr, Err: ee}
	}
	ee.Stderr = c.stderr.Bytes()
	return ee
}

// LocalAddr returns an address naming this machine.
func (c *Conn) LocalAddr() net.Addr { return addr("local") }

// RemoteAddr returns an address naming the target and the bridge, such
// as "ssh:box hc connect".
func (c *Conn) RemoteAddr() net.Addr { return addr(c.remote) }

// SetDeadline sets the read and write deadlines.
func (c *Conn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

// SetReadDeadline sets the deadline for Read calls.
func (c *Conn) SetReadDeadline(t time.Time) error {
	if err := c.r.SetReadDeadline(t); err != nil {
		return fmt.Errorf("hostexec: set read deadline: %w", err)
	}
	return nil
}

// SetWriteDeadline sets the deadline for Write calls.
func (c *Conn) SetWriteDeadline(t time.Time) error {
	if err := c.w.f.SetWriteDeadline(t); err != nil {
		return fmt.Errorf("hostexec: set write deadline: %w", err)
	}
	return nil
}

// addr is a net.Addr for a Conn's ends.
type addr string

// Network returns "hostexec".
func (a addr) Network() string { return "hostexec" }

// String returns the address text.
func (a addr) String() string { return string(a) }

// DialCommand starts name with arg on the Host and returns a connection
// to its standard input and output, for programs that bridge a protocol
// over stdio, such as "hc connect", "socat - UNIX-CONNECT:/path" or
// "nc -U /path". Output from login scripts never reaches the Conn: the
// stream is binary-safe from the first byte the program writes.
//
// ctx bounds the dial only; the program runs until the Conn is closed or
// the program exits. Errors are those of [Cmd.Start].
func (h *Host) DialCommand(ctx context.Context, name string, arg ...string) (*Conn, error) {
	cmd := h.Command(name, arg...)
	return dial(ctx, cmd, h.String(), h.String()+" "+cmd.String(), false)
}

// DialUnix connects to the Unix socket at path, an absolute path on the
// target.
//
// On the local machine it dials directly. Over SSH it first checks that
// path is a socket (fs.ErrNotExist otherwise), then runs ssh -W path over
// the shared connection; the server must allow stream-local forwarding
// (AllowStreamLocalForwarding, on by default). For containers it returns
// [errors.ErrUnsupported]: use [Host.DialCommand] with a stdio bridge
// such as "socat - UNIX-CONNECT:/path" instead.
func (h *Host) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	if err := h.checkOpen(); err != nil {
		return nil, err
	}
	if err := checkPath("dial", path); err != nil {
		return nil, err
	}
	if h.drv != nil {
		return h.drv.dialUnix(ctx, path)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("hostexec: %w", err)
	}
	return conn, nil
}

// dial starts cmd with its stdin and stdout piped into a Conn.
func dial(ctx context.Context, cmd *Cmd, host, remote string, transport bool) (*Conn, error) {
	if _, err := cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if _, err := cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	stderr := &tailBuffer{max: outputLimit}
	cmd.Stderr = stderr
	if err := cmd.start(ctx, context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}
	return &Conn{
		cmd:       cmd,
		r:         cmd.outUser,
		w:         cmd.stdinUser,
		stderr:    stderr,
		host:      host,
		remote:    remote,
		transport: transport,
	}, nil
}
