package hostexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"syscall"
)

// Host is a place where programs run and files live: this machine, an SSH
// host or a container. Create one with [Local], [SSH], [Docker], [Podman]
// or [StartContainer].
//
// The zero Host is the local machine with default settings, ready to use.
// Remote Hosts drive the system's ssh, docker or podman binary. They need
// /bin/sh and dd on the target to run programs; [Cmd.Signal] and
// cancellation use kill; the file operations use cat, chmod, mkdir,
// mktemp, mv, readlink, rm, rmdir and wc, and [Host.WriteFS] also tar.
//
// A Host is safe for concurrent use and must not be copied after first
// use. Call [Host.Close] when done with a remote Host, to stop its SSH
// connection or remove its container.
type Host struct {
	mu     sync.Mutex
	closed bool

	cfg commonConfig
	// pdeathsig is the local parent-death signal; zero means none.
	pdeathsig syscall.Signal
	drv       driver // nil for the local machine
}

// driver is a remote backend: SSH or a container engine.
type driver interface {
	// name returns the target as Host.String prints it.
	name() string
	// transport returns a Cmd, not yet started, that runs the bootstrap
	// on the target. Its stdin must receive the framed script.
	transport(ctx context.Context) (*Cmd, error)
	// connect establishes the transport now.
	connect(ctx context.Context) error
	// close releases the transport.
	close() error
	// via returns the herdr-core "via" command line.
	via() (string, error)
	// dialUnix connects to a Unix socket on the target.
	dialUnix(ctx context.Context, path string) (*Conn, error)
	// classify returns ErrAuth or ErrHostKey if the client's stderr
	// shows that failure, else nil.
	classify(stderr string) error
}

// Local returns a Host for the local machine. It behaves like the zero
// Host plus opts.
//
// Programs run directly through os/exec, each in its own process group so
// that [Cmd.Signal] reaches the program's children. File operations use
// the os package.
func Local(opts ...LocalOption) *Host {
	var cfg localConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyLocal(&cfg)
		}
	}
	return &Host{cfg: cfg.common, pdeathsig: cfg.pdeathsig}
}

// String describes the target: "local", "ssh:<dest>", "docker:<name>" or
// "podman:<name>". Container targets whose engine runs on another Host
// add "@" and that Host, as in "docker:web@ssh:box".
func (h *Host) String() string {
	if h.drv == nil {
		return "local"
	}
	return h.drv.name()
}

// Connect establishes the connection to the target now, so that
// authentication and host-key problems show up early. Calling it is
// optional: every method connects on first use.
//
// For SSH it starts the shared connection (an ssh ControlMaster); for a
// container it runs "true" in it. For the local machine it does nothing.
// It returns ErrClosed after Close, and a [*TransportError] (which may
// wrap [ErrAuth] or [ErrHostKey]) if the target cannot be reached.
func (h *Host) Connect(ctx context.Context) error {
	if err := h.checkOpen(); err != nil {
		return err
	}
	if h.drv == nil {
		return nil
	}
	return h.drv.connect(ctx)
}

// Close releases the Host. For SSH it stops the shared connection (ssh -O
// exit) and removes its private control directory; programs still running
// over it lose their connection. For a container from [StartContainer] it
// removes the container (rm -f). Close is idempotent; afterwards every
// method returns [ErrClosed].
//
// It returns a [*TransportError] with Op "close" if ssh could not stop the
// shared connection or the engine client is missing, and the engine
// client's [*ExitError] if the engine could not remove the container.
func (h *Host) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.mu.Unlock()
	if h.drv == nil {
		return nil
	}
	return h.drv.close()
}

// Command returns a Cmd that runs name with arg on the Host, like
// [os/exec.Command]. name is looked up in the target's PATH unless it
// contains a slash. Nothing happens until [Cmd.Start] or one of the
// methods that call it.
func (h *Host) Command(name string, arg ...string) *Cmd {
	return &Cmd{Args: append([]string{name}, arg...), host: h}
}

// Via returns the host as a herdr-core "via" command: a POSIX shell
// command line that runs a shell line on the target when that line is
// appended as its last argument ("ssh ... -- dest", "docker exec -i NAME
// /bin/sh -c"). It reaches the target the same way the Host does, but
// without the Host's private shared connection, so it keeps working
// after Close.
//
// It returns [errors.ErrUnsupported] for the local machine and for
// containers whose engine runs on another Host.
func (h *Host) Via() (string, error) {
	if h.drv == nil {
		return "", fmt.Errorf("hostexec: via for local: %w", errors.ErrUnsupported)
	}
	return h.drv.via()
}

func (h *Host) checkOpen() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return fmt.Errorf("hostexec: %s: %w", h.String(), ErrClosed)
	}
	return nil
}

// debug logs msg with attrs when the Host has a logger.
func (h *Host) debug(ctx context.Context, msg string, attrs ...slog.Attr) {
	if h.cfg.logger == nil {
		return
	}
	h.cfg.logger.LogAttrs(ctx, slog.LevelDebug, msg, append([]slog.Attr{slog.String("host", h.String())}, attrs...)...)
}
