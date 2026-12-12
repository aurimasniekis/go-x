package hostexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
	"github.com/aurimasniekis/go-x/hostexec/internal/shquote"
)

// HostKeyPolicy says how ssh treats host keys it does not know.
type HostKeyPolicy int

const (
	// HostKeyStrict accepts only keys already in the known-hosts files
	// (StrictHostKeyChecking=yes). Unknown or changed keys fail with
	// [ErrHostKey]. It is the default.
	HostKeyStrict HostKeyPolicy = iota

	// HostKeyAcceptNew trusts and records the key of a host seen for the
	// first time (StrictHostKeyChecking=accept-new), so the first
	// connection can be intercepted. Changed keys still fail.
	HostKeyAcceptNew
)

type sshConfig struct {
	common         commonConfig
	user           string
	binary         string
	port           int
	identity       string
	configFile     string
	knownHosts     []string
	hostKey        HostKeyPolicy
	connectTimeout time.Duration
	aliveInterval  time.Duration
	aliveCount     int
	persist        time.Duration
	noMux          bool
	extra          []string // "-o", "key=value" pairs
}

type sshOption func(cfg *sshConfig)

func (o sshOption) applySSH(cfg *sshConfig) { o(cfg) }

// WithSSHBinary sets the ssh program. The default is "ssh", looked up in
// this process's PATH.
func WithSSHBinary(path string) SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.binary = path })
}

// WithPort sets the port to connect to (ssh -p). The default comes from
// the destination or the ssh configuration, else 22.
func WithPort(port int) SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.port = port })
}

// WithIdentityFile makes ssh authenticate with the private key at path
// only (ssh -i path -o IdentitiesOnly=yes).
func WithIdentityFile(path string) SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.identity = path })
}

// WithConfigFile makes ssh read path instead of the user's
// ~/.ssh/config (ssh -F). "/dev/null" ignores every configuration file,
// for fully explicit settings.
func WithConfigFile(path string) SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.configFile = path })
}

// WithKnownHostsFile trusts only the host keys in paths
// (UserKnownHostsFile with these paths, GlobalKnownHostsFile=/dev/null),
// which pins the server's key. Paths must not contain '"'.
func WithKnownHostsFile(paths ...string) SSHOption {
	paths = slices.Clone(paths)
	return sshOption(func(cfg *sshConfig) { cfg.knownHosts = append(cfg.knownHosts, paths...) })
}

// WithHostKeyPolicy sets how unknown host keys are treated. The default
// is [HostKeyStrict].
func WithHostKeyPolicy(p HostKeyPolicy) SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.hostKey = p })
}

// WithConnectTimeout bounds how long ssh waits to connect
// (ConnectTimeout), rounded up to whole seconds. The default is 10s;
// d <= 0 keeps it.
func WithConnectTimeout(d time.Duration) SSHOption {
	return sshOption(func(cfg *sshConfig) {
		if d > 0 {
			cfg.connectTimeout = d
		}
	})
}

// WithKeepAlive makes ssh probe the server every interval and give up
// after count unanswered probes (ServerAliveInterval and
// ServerAliveCountMax), so a dead link is noticed. The default is 15s and
// 4. An interval <= 0 turns the probes off; count <= 0 keeps 4.
func WithKeepAlive(interval time.Duration, count int) SSHOption {
	return sshOption(func(cfg *sshConfig) {
		cfg.aliveInterval = max(interval, 0)
		if count > 0 {
			cfg.aliveCount = count
		}
	})
}

// WithControlPersist sets how long the shared connection stays open
// without sessions (ControlPersist), rounded up to whole seconds. It also
// bounds how long a master outlives a crashed process. The default is
// 60s; idle <= 0 keeps it.
func WithControlPersist(idle time.Duration) SSHOption {
	return sshOption(func(cfg *sshConfig) {
		if idle > 0 {
			cfg.persist = idle
		}
	})
}

// WithoutMultiplexing makes every command open its own SSH connection
// instead of sharing one (ControlMaster=no, ControlPath=none). Use it for
// servers that refuse session multiplexing.
func WithoutMultiplexing() SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.noMux = true })
}

// WithSSHOption passes -o key=value to ssh, before every option the Host
// sets itself. ssh keeps the first value it sees for a key, so this
// overrides the Host's defaults and the user's configuration. It is the
// only way to weaken host-key checking: WithSSHOption
// ("StrictHostKeyChecking", "no") accepts any key and so allows
// man-in-the-middle attacks. key must be a single word and value a
// single line.
func WithSSHOption(key, value string) SSHOption {
	return sshOption(func(cfg *sshConfig) { cfg.extra = append(cfg.extra, "-o", key+"="+value) })
}

// SSH returns a Host reached through the system's ssh client. dest is
// anything ssh accepts: an alias from the ssh configuration,
// "[user@]host" or "ssh://[user@]host[:port]". It is passed to ssh
// unchanged.
//
// By default the Host uses the user's ssh configuration and keys, runs
// ssh in batch mode (no password or passphrase prompts), checks host keys
// strictly, gives up connecting after 10s, sends keepalives every 15s and
// shares one connection between all its commands (an ssh ControlMaster
// with a private control socket, closed after 60s idle or by Close). It
// never allocates a terminal and turns off agent, X11 and port
// forwarding.
//
// SSH checks its arguments only: it returns an error wrapping
// [fs.ErrInvalid] if dest is empty, starts with '-' or contains
// whitespace or control characters, or if an option is malformed. It
// does not connect; see [Host.Connect].
func SSH(dest string, opts ...SSHOption) (*Host, error) {
	if err := checkTarget("ssh destination", dest); err != nil {
		return nil, err
	}
	cfg := sshConfig{
		binary:         "ssh",
		connectTimeout: 10 * time.Second,
		aliveInterval:  15 * time.Second,
		aliveCount:     4,
		persist:        60 * time.Second,
	}
	for _, opt := range opts {
		if opt != nil {
			opt.applySSH(&cfg)
		}
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	d := &sshDriver{dest: dest, cfg: cfg, sem: make(chan struct{}, 1)}
	h := &Host{cfg: cfg.common, drv: d}
	d.host = h
	return h, nil
}

func (cfg *sshConfig) check() error {
	if cfg.binary == "" || strings.HasPrefix(cfg.binary, "-") {
		return invalid(fmt.Sprintf("ssh binary %q", cfg.binary))
	}
	if cfg.port < 0 || cfg.port > 65535 {
		return invalid(fmt.Sprintf("port %d", cfg.port))
	}
	if cfg.hostKey != HostKeyStrict && cfg.hostKey != HostKeyAcceptNew {
		return invalid(fmt.Sprintf("host key policy %d", cfg.hostKey))
	}
	for _, s := range []string{cfg.user, cfg.identity, cfg.configFile} {
		if strings.ContainsFunc(s, isControl) {
			return invalid("control character in ssh option")
		}
	}
	if strings.HasPrefix(cfg.user, "-") {
		return invalid(fmt.Sprintf("user %q", cfg.user))
	}
	for _, p := range cfg.knownHosts {
		if p == "" || strings.ContainsFunc(p, isControl) || strings.Contains(p, `"`) {
			return invalid(fmt.Sprintf("known hosts file %q", p))
		}
	}
	for i := 1; i < len(cfg.extra); i += 2 {
		key, value, _ := strings.Cut(cfg.extra[i], "=")
		if key == "" || strings.ContainsFunc(key, unicode.IsSpace) || strings.ContainsFunc(key+value, isControl) {
			return invalid(fmt.Sprintf("ssh option %q", cfg.extra[i]))
		}
	}
	return nil
}

// sshDriver runs commands through the ssh client.
type sshDriver struct {
	dest string
	cfg  sshConfig
	host *Host

	sem chan struct{} // held while the master is checked or started

	mu      sync.Mutex
	dir     string // private control directory; "" until first use
	master  bool   // a master was started
	stopped bool
}

func (d *sshDriver) name() string { return "ssh:" + d.dest }

// args returns the options every ssh invocation shares.
func (d *sshDriver) args() []string {
	cfg := &d.cfg
	strict := "yes"
	if cfg.hostKey == HostKeyAcceptNew {
		strict = "accept-new"
	}
	a := slices.Concat(cfg.extra, []string{
		"-T", "-e", "none", "-x", "-a",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=" + strict,
		"-o", "ConnectTimeout=" + seconds(cfg.connectTimeout),
		"-o", "ServerAliveInterval=" + seconds(cfg.aliveInterval),
		"-o", "ServerAliveCountMax=" + strconv.Itoa(cfg.aliveCount),
		"-o", "ClearAllForwardings=yes",
		"-o", "LogLevel=ERROR",
	})
	if cfg.configFile != "" {
		a = append(a, "-F", cfg.configFile)
	}
	if cfg.user != "" {
		a = append(a, "-l", cfg.user)
	}
	if cfg.port != 0 {
		a = append(a, "-p", strconv.Itoa(cfg.port))
	}
	if cfg.identity != "" {
		a = append(a, "-i", cfg.identity, "-o", "IdentitiesOnly=yes")
	}
	if len(cfg.knownHosts) > 0 {
		files := make([]string, len(cfg.knownHosts))
		for i, p := range cfg.knownHosts {
			if strings.ContainsFunc(p, unicode.IsSpace) {
				p = `"` + p + `"`
			}
			files[i] = p
		}
		a = append(a, "-o", "UserKnownHostsFile="+strings.Join(files, " "), "-o", "GlobalKnownHostsFile=/dev/null")
	}
	return a
}

// seconds renders d for ssh, rounded up to whole seconds.
func seconds(d time.Duration) string {
	return strconv.FormatInt(int64((d+time.Second-1)/time.Second), 10)
}

func (d *sshDriver) transport(ctx context.Context) (*Cmd, error) {
	ctl, err := d.control(ctx)
	if err != nil {
		return nil, err
	}
	args := slices.Concat(d.args(), ctl, []string{"--", d.dest, script.Login})
	return localClient(d.cfg.binary, args), nil
}

// localClient returns a Cmd that runs a client program on this machine,
// in this process's environment.
func localClient(binary string, args []string) *Cmd {
	return (&Host{}).Command(binary, args...)
}

// control returns the options that make ssh use the shared connection,
// starting it if needed.
func (d *sshDriver) control(ctx context.Context) ([]string, error) {
	if d.cfg.noMux {
		return []string{"-o", "ControlMaster=no", "-o", "ControlPath=none"}, nil
	}
	select {
	case d.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("hostexec: connect %s: %w", d.name(), ctx.Err())
	}
	defer func() { <-d.sem }()

	d.mu.Lock()
	stopped, dir := d.stopped, d.dir
	d.mu.Unlock()
	if stopped {
		return nil, fmt.Errorf("hostexec: %s: %w", d.name(), ErrClosed)
	}
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp(controlBase(), "hostexec-"); err != nil {
			return nil, &TransportError{Host: d.name(), Op: "connect", Err: err}
		}
		d.mu.Lock()
		d.dir = dir
		d.mu.Unlock()
	}
	sock := filepath.Join(dir, "m")
	ctl := []string{"-o", "ControlMaster=no", "-o", "ControlPath=" + sock}
	if _, err := os.Stat(sock); err == nil {
		return ctl, nil
	}
	if err := d.startMaster(ctx, dir, sock); err != nil {
		return nil, err
	}
	return ctl, nil
}

// controlBase returns a directory for control sockets whose paths fit in
// a Unix socket address (104 bytes on macOS), leaving room for ssh's
// temporary suffix.
func controlBase() string {
	if base := os.TempDir(); len(base)+len("/hostexec-1234567890/m.XXXXXXXXXXXXXXXXXXXX") < 100 {
		return base
	}
	return "/tmp"
}

// startMaster starts a background ssh that holds the shared connection.
// Its stderr goes to a file: a pipe would stay open as long as the
// master runs.
func (d *sshDriver) startMaster(ctx context.Context, dir, sock string) error {
	errFile, err := os.Create(filepath.Join(dir, "master.log"))
	if err != nil {
		return &TransportError{Host: d.name(), Op: "connect", Err: err}
	}
	defer func() { _ = errFile.Close() }()
	args := slices.Concat(d.args(), []string{
		"-o", "ControlMaster=yes",
		"-o", "ControlPersist=" + seconds(d.cfg.persist),
		"-o", "ControlPath=" + sock,
		"-f", "-N", "--", d.dest,
	})
	cmd := localClient(d.cfg.binary, args)
	cmd.Stderr = errFile
	d.host.debug(ctx, "hostexec: start ssh master", slog.Any("args", args))
	runErr := cmd.Run(ctx)
	stderr := readTail(errFile)
	if runErr != nil {
		return d.transportErr("connect", stderr, runErr)
	}
	if _, err := os.Stat(sock); err != nil {
		return &TransportError{Host: d.name(), Op: "connect", Stderr: stderr, Err: errNoMaster}
	}
	d.mu.Lock()
	d.master = true
	d.mu.Unlock()
	return nil
}

var errNoMaster = errors.New("hostexec: ssh master exited without a control socket")

// readTail returns the end of the file f.
func readTail(f *os.File) string {
	b := &tailBuffer{max: outputLimit}
	if _, err := f.Seek(0, io.SeekStart); err == nil {
		_, _ = io.Copy(b, f)
	}
	return b.String()
}

// transportErr wraps a failure of the ssh client itself.
func (d *sshDriver) transportErr(op, stderr string, err error) error {
	if te, ok := errors.AsType[*TransportError](err); ok {
		return te
	}
	if errors.Is(err, ErrNotFound) {
		err = fmt.Errorf("%s: %w", d.cfg.binary, errClientNotFound)
	}
	if cause := d.classify(stderr); cause != nil {
		err = cause
	}
	return &TransportError{Host: d.name(), Op: op, Stderr: stderr, Err: err}
}

func (d *sshDriver) classify(stderr string) error {
	switch {
	case strings.Contains(stderr, "Host key verification failed"),
		strings.Contains(stderr, "REMOTE HOST IDENTIFICATION HAS CHANGED"),
		strings.Contains(stderr, "host key is known for"):
		return ErrHostKey
	case strings.Contains(stderr, "Permission denied ("),
		strings.Contains(stderr, "Too many authentication failures"):
		return ErrAuth
	}
	return nil
}

func (d *sshDriver) connect(ctx context.Context) error {
	if d.cfg.noMux {
		return d.host.Command("true").Run(ctx)
	}
	_, err := d.control(ctx)
	return err
}

func (d *sshDriver) close() error {
	d.sem <- struct{}{} // wait for a master being started
	defer func() { <-d.sem }()
	d.mu.Lock()
	d.stopped = true
	dir, master := d.dir, d.master
	d.mu.Unlock()
	if dir == "" {
		return nil
	}
	var err error
	sock := filepath.Join(dir, "m")
	if _, serr := os.Stat(sock); master && serr == nil {
		args := slices.Concat(d.args(), []string{"-o", "ControlPath=" + sock, "-O", "exit", "--", d.dest})
		cmd := localClient(d.cfg.binary, args)
		var stderr tailBuffer
		stderr.max = outputLimit
		cmd.Stderr = &stderr
		if rerr := cmd.Run(context.Background()); rerr != nil {
			err = d.transportErr("close", stderr.String(), rerr)
		}
	}
	if rerr := os.RemoveAll(dir); rerr != nil && err == nil {
		err = fmt.Errorf("hostexec: remove control directory: %w", rerr)
	}
	return err
}

func (d *sshDriver) via() (string, error) {
	return shquote.Join(slices.Concat([]string{d.cfg.binary}, d.args(), []string{"--", d.dest})), nil
}

func (d *sshDriver) dialUnix(ctx context.Context, path string) (*Conn, error) {
	if _, err := d.host.runOp(ctx, "dial", path, script.SocketExists, nil, path); err != nil {
		return nil, err
	}
	ctl, err := d.control(ctx)
	if err != nil {
		return nil, err
	}
	args := slices.Concat(d.args(), ctl, []string{"-W", path, "--", d.dest})
	d.host.debug(ctx, "hostexec: dial", slog.Any("transport", args))
	conn, err := dial(ctx, localClient(d.cfg.binary, args), d.name(), d.name()+" "+path, true)
	if err != nil {
		return nil, d.transportErr("dial", "", err)
	}
	return conn, nil
}

// checkTarget reports whether s is usable as an ssh destination or a
// container name: not empty, no leading '-', no spaces or control
// characters.
func checkTarget(what, s string) error {
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || isControl(r) }) {
		return invalid(fmt.Sprintf("%s %q", what, s))
	}
	return nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

var _ net.Conn = (*Conn)(nil)
