package core

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core/internal/endpoint"
)

// handshakeTimeout bounds the hc-tcp1 handshake, as hc does.
const handshakeTimeout = 2 * time.Second

// SocketPath returns where the core of session listens on this machine,
// resolved exactly as hc resolves it: HC_SOCKET; the socket key of
// $XDG_CONFIG_HOME/herdr-core/config.toml (default ~/.config);
// $XDG_RUNTIME_DIR/herdr-core/SESSION.sock; /run/user/UID/herdr-core/
// SESSION.sock when /run/user/UID exists; else
// $XDG_STATE_HOME/herdr-core/SESSION/SESSION.sock (default
// ~/.local/state). An empty session means HC_SESSION, else "default".
// lookupEnv reads the environment; nil means os.LookupEnv. The path may
// hold a Unix socket or an hc-tcp1 record; DialSocket handles both.
//
// Like hc, it ignores a config.toml that cannot be read or parsed.
//
// Errors: ErrInvalid for a session that cannot be a folder name
// ("." or "..", control characters, or any of / \ : * ? " < > |);
// ErrSocketPath when the path is too long for a Unix socket here.
func SocketPath(session string, lookupEnv func(string) (string, bool)) (string, error) {
	p, err := resolve(session, lookupEnv)
	if err != nil {
		return "", err
	}
	return p.Socket, nil
}

func resolve(session string, lookupEnv func(string) (string, bool)) (endpoint.Paths, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	if session == "" {
		session, _ = lookupEnv("HC_SESSION")
	}
	name, err := endpoint.Session(session)
	if err != nil {
		return endpoint.Paths{}, fmt.Errorf("core: %w: %w", ErrInvalid, err)
	}
	p, err := endpoint.Resolve(endpoint.Env{
		Lookup:   lookupEnv,
		UID:      os.Getuid(),
		IsDir:    func(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() },
		ReadFile: os.ReadFile,
	}, name)
	if err != nil {
		return endpoint.Paths{}, fmt.Errorf("core: %w: %w", ErrSocketPath, err)
	}
	return p, nil
}

// Dial connects to the core of the session on this machine (WithSession,
// default HC_SESSION, else "default"), at the endpoint SocketPath
// resolves (read through WithLookupEnv). It never starts a core: use
// CLI.StartServer, or DialCommand, for that.
//
// Errors: those of SocketPath and DialSocket.
func Dial(ctx context.Context, opts ...Option) (*Client, error) {
	o := newOptions(opts)
	p, err := resolve(o.session, o.lookupEnv)
	if err != nil {
		return nil, err
	}
	return DialSocket(ctx, p.Socket, opts...)
}

// DialSocket connects to the core listening at path and performs the
// hello handshake (see NewClient). path is a Unix socket, a symbolic link
// to one, or an hc-tcp1 record: a 0600 file naming a loopback port and a
// secret, which hc writes where sockets are blocked. For a record,
// DialSocket checks its ownership and mode as hc does, connects to
// 127.0.0.1 and proves it knows the secret within 2s.
//
// Errors: ErrNotRunning when nothing is at path or nobody accepts;
// ErrEndpoint for a record that fails its checks, a link to something
// other than a socket, or a failed loopback handshake; ErrUnsupported
// outside Unix (use DialCommand there); and NewClient's errors.
func DialSocket(ctx context.Context, path string, opts ...Option) (*Client, error) {
	kind, err := endpoint.Classify(path)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return nil, fmt.Errorf("core: dial %s: %w: sockets on this system; use DialCommand", path, ErrUnsupported)
	case errors.Is(err, endpoint.ErrRecord):
		return nil, fmt.Errorf("core: dial %s: %w: %w", path, ErrEndpoint, err)
	case err != nil:
		return nil, fmt.Errorf("core: dial %s: %w", path, err)
	}
	var conn net.Conn
	switch kind {
	case endpoint.Missing:
		return nil, fmt.Errorf("core: dial %s: %w", path, ErrNotRunning)
	case endpoint.TCP:
		conn, err = dialTCP(ctx, path)
	default:
		var d net.Dialer
		conn, err = d.DialContext(ctx, "unix", path)
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w: %w", ErrNotRunning, err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("core: dial %s: %w", path, err)
	}
	return NewClient(ctx, conn, opts...)
}

func dialTCP(ctx context.Context, path string) (net.Conn, error) {
	rec, err := endpoint.ReadRecord(path)
	if err != nil {
		if errors.Is(err, endpoint.ErrRecord) {
			return nil, fmt.Errorf("%w: %w", ErrEndpoint, err)
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(rec.Port))))
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("%w: %w", ErrNotRunning, err)
		}
		return nil, err //nolint:wrapcheck // DialSocket wraps it with the path
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	err = endpoint.Handshake(conn, rec.Secret, rand.Reader)
	if !stop() || err != nil {
		_ = conn.Close()
		if err == nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", ErrEndpoint, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
