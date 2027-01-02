// Package pipe copies the connections to a Unix socket to one TCP address.
package pipe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

// The defaults of Config.
const (
	DefaultMaxConnections  = 1088
	DefaultIdleTimeout     = 65 * time.Minute
	DefaultDialTimeout     = 10 * time.Second
	DefaultShutdownTimeout = 5 * time.Second
	// DefaultHalfClosedTimeout is the idle limit once one side has ended.
	DefaultHalfClosedTimeout = 2 * time.Minute
)

// lingerTimeout is how long input is still read and dropped after the other
// side stopped taking it, while its answer is on the way.
const lingerTimeout = 5 * time.Second

// warnEvery is how often a warning of one kind is written.
const warnEvery = time.Minute

var (
	errDirectory = errors.New("the directory of the socket is not private to this user")
	errNotSocket = errors.New("the socket path exists and is not a socket")
)

// Config says what to listen on and where to copy to. A zero limit is its
// default.
type Config struct {
	Socket          string
	Address         string
	MaxConnections  int
	IdleTimeout     time.Duration
	DialTimeout     time.Duration
	ShutdownTimeout time.Duration
	// HalfClosedTimeout replaces a longer IdleTimeout once one direction of a
	// connection has ended.
	HalfClosedTimeout time.Duration
	Logger            *slog.Logger
	// Dial connects to Address. Default: a net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Ready, if set, is called once the socket accepts connections.
	Ready func()

	linger time.Duration // lingerTimeout, but for tests
}

func (c Config) withDefaults() Config {
	if c.MaxConnections == 0 {
		c.MaxConnections = DefaultMaxConnections
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = DefaultIdleTimeout
	}
	if c.DialTimeout == 0 {
		c.DialTimeout = DefaultDialTimeout
	}
	if c.ShutdownTimeout == 0 {
		c.ShutdownTimeout = DefaultShutdownTimeout
	}
	if c.HalfClosedTimeout == 0 {
		c.HalfClosedTimeout = DefaultHalfClosedTimeout
	}
	if c.linger == 0 {
		c.linger = lingerTimeout
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Dial == nil {
		c.Dial = (&net.Dialer{}).DialContext
	}
	return c
}

// Run listens on the socket and copies until ctx ends. Then it removes the
// socket, if that is still the one it made, waits ShutdownTimeout for the open connections, cuts the rest and
// returns nil. It returns an error when the socket cannot be served.
func Run(ctx context.Context, c Config) error {
	c = c.withDefaults()
	l, err := listen(ctx, c.Socket)
	if err != nil {
		return err
	}
	return c.serve(ctx, l)
}

// serve takes the connections of l until ctx ends, and closes it.
func (c Config) serve(ctx context.Context, l net.Listener) error {
	defer func() { _ = l.Close() }()
	// Open connections outlive ctx by the shutdown timeout.
	open, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	if c.Ready != nil {
		c.Ready()
	}

	var wg sync.WaitGroup
	slots := make(chan struct{}, c.MaxConnections)
	var full, unreachable, broken throttle
	failures := 0
	var failed error
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(err, net.ErrClosed) {
				failed = fmt.Errorf("accept: %w", err)
				break
			}
			failures++
			if n, ok := broken.pass(); ok {
				c.Logger.WarnContext(ctx, "pipe: accept failed", "error", err, "earlier", n)
			}
			select {
			case <-ctx.Done():
			case <-time.After(backoff.Policy{Base: 5 * time.Millisecond, Max: time.Second}.Delay(failures, nil)):
			}
			continue
		}
		failures = 0
		select {
		case slots <- struct{}{}:
		default:
			if n, ok := full.pass(); ok {
				c.Logger.WarnContext(ctx, "pipe: too many connections, one closed", "limit", c.MaxConnections, "earlier", n)
			}
			_ = conn.Close()
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := c.handle(open, conn); err != nil && open.Err() == nil {
				if n, ok := unreachable.pass(); ok {
					c.Logger.WarnContext(ctx, "pipe: dial failed", "error", err, "earlier", n)
				}
			}
		})
	}

	ended := make(chan struct{})
	go func() {
		wg.Wait()
		close(ended)
	}()
	if failed == nil {
		select {
		case <-ended:
		case <-time.After(c.ShutdownTimeout):
		}
	}
	cut()
	<-ended
	return failed
}

// listen removes a socket that an earlier run left and serves path, for this
// user only. The directory is checked first: it keeps others away from the
// socket also before its mode is set, and from putting something in its place.
func listen(ctx context.Context, path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("directory of the socket: %w", err)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !info.IsDir():
		return nil, fmt.Errorf("%w: %s is no directory", errDirectory, dir)
	case !ok || int(owner.Uid) != os.Geteuid():
		return nil, fmt.Errorf("%w: %s belongs to another user", errDirectory, dir)
	case info.Mode().Perm()&0o077 != 0:
		return nil, fmt.Errorf("%w: %s has mode %04o", errDirectory, dir, info.Mode().Perm())
	}
	switch info, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("socket: %w", err)
	case info.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("%w: %s", errNotSocket, path)
	default:
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove the stale socket: %w", err)
		}
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	// Close of the listener would remove whatever is at the path by then.
	l.SetUnlinkOnClose(false)
	made, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("socket: %w", err), l.Close())
	}
	s := &ownSocket{UnixListener: l, path: path, made: made}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("mode of the socket: %w", err), s.Close())
	}
	return s, nil
}

// ownSocket removes its socket when closed, unless something else, such as the
// socket of a newer pipe, is at the path by then.
type ownSocket struct {
	*net.UnixListener

	path string
	made fs.FileInfo
	once sync.Once
	err  error
}

// Close removes the socket and closes the listener, once.
func (s *ownSocket) Close() error {
	s.once.Do(func() {
		// Before the listener is closed: until then the socket keeps its inode,
		// so that no later file can pass for it.
		if now, err := os.Lstat(s.path); err == nil && os.SameFile(s.made, now) {
			_ = os.Remove(s.path)
		}
		s.err = s.UnixListener.Close()
	})
	return s.err
}

type halfCloser interface{ CloseWrite() error }

// handle copies between w and one connection to the address until both
// directions have ended. The error is that of the dial.
func (c Config) handle(ctx context.Context, w net.Conn) error {
	defer func() { _ = w.Close() }()
	dialing, done := context.WithTimeout(ctx, c.DialTimeout)
	g, err := c.Dial(dialing, "tcp", c.Address)
	done()
	if err != nil {
		return fmt.Errorf("dial %s: %w", c.Address, err)
	}
	defer func() { _ = g.Close() }()

	var once sync.Once
	abort := func() {
		once.Do(func() {
			_ = w.Close()
			_ = g.Close()
		})
	}
	stop := context.AfterFunc(ctx, abort)
	defer stop()
	idle := time.AfterFunc(c.IdleTimeout, abort)
	defer idle.Stop()
	var mu sync.Mutex
	limit := c.IdleTimeout
	active := func() {
		mu.Lock()
		defer mu.Unlock()
		idle.Reset(limit)
	}
	// Once a side has ended, it may be gone for good: the relay closes a
	// connection that it gave up on, which looks the same as the end of what it
	// sends. The other direction then has to keep moving.
	ending := func() {
		mu.Lock()
		defer mu.Unlock()
		limit = min(limit, c.HalfClosedTimeout)
		idle.Reset(limit)
	}

	var wg sync.WaitGroup
	copyTo := func(dst, src net.Conn) {
		readErr, writeErr := forward(dst, src, active)
		if readErr == nil {
			ending()
		}
		switch {
		case readErr != nil:
			abort()
		case writeErr != nil:
			// Closing now could lose what the other direction still carries.
			_ = src.SetReadDeadline(time.Now().Add(c.linger))
			_, _ = io.Copy(io.Discard, src)
		default:
			if h, ok := dst.(halfCloser); ok {
				_ = h.CloseWrite()
			} else {
				abort()
			}
		}
	}
	wg.Go(func() { copyTo(g, w) })
	wg.Go(func() { copyTo(w, g) })
	wg.Wait()
	return nil
}

// forward copies src to dst until src ends, calling active for every chunk that
// went through. It tells a failure of src from one of dst; both are nil after a
// clean end of src.
func forward(dst io.Writer, src io.Reader, active func()) (readErr, writeErr error) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return nil, werr //nolint:wrapcheck // the caller only asks which side failed
			}
			active()
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil, nil
		case err != nil:
			return err, nil //nolint:wrapcheck // the caller only asks which side failed
		}
	}
}

// throttle lets one warning through in warnEvery and counts the others: a
// workload chooses how often it connects.
type throttle struct {
	mu      sync.Mutex
	next    time.Time
	dropped int
}

func (t *throttle) pass() (dropped int, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if now.Before(t.next) {
		t.dropped++
		return 0, false
	}
	dropped, t.dropped, t.next = t.dropped, 0, now.Add(warnEvery)
	return dropped, true
}
