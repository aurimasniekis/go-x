//go:build unix

package core_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/hostexec"
)

// TestMain doubles as a fake herdr-core: with HERDR_CORE_FAKE=1 the test
// binary serves a fake core on its standard input and output, and
// records its arguments and X_TEST in HERDR_CORE_FAKE_ARGS. Some
// arguments make it answer as hc's CLI commands instead.
func TestMain(m *testing.M) {
	if os.Getenv("HERDR_CORE_FAKE") == "1" {
		os.Exit(fakeMain(os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func fakeMain(stdout, stderr io.Writer) int {
	args := strings.Join(os.Args[1:], " ")
	if p := os.Getenv("HERDR_CORE_FAKE_ARGS"); p != "" {
		line := args + "|" + os.Getenv("X_TEST")
		if os.Getenv("HERDR_CORE_FAKE_CLI") == "1" {
			_, inTerminal := os.LookupEnv("HC_TERMINAL_ID")
			line += "|" + os.Getenv("HC_SESSION") + "|" + strconv.FormatBool(inTerminal)
		}
		_ = os.WriteFile(p, []byte(line), 0o600) //nolint:gosec // the path comes from the test that started this fake
	}
	switch {
	case args == "--version":
		_, _ = fmt.Fprintln(stdout, "hc 0.1.23")
	case args == "--json server start":
		_, _ = fmt.Fprintln(stdout, `{"core":{"id":"x","name":"fake"},"version":"0.1.23","pid":1,"uptime_ms":0,"holders":[],"live":0,"finished":0}`)
	case args == "--json server stop":
		_, _ = fmt.Fprintln(stdout, `{"stopped":true}`)
	case strings.HasPrefix(args, "--json update"), args == "--json machine update box":
		_, _ = fmt.Fprintln(stdout, `{"updated":true}`)
	case args == "--json machine update gone":
		_, _ = fmt.Fprintln(stderr, `{"error":{"kind":"machine_unknown","message":"unknown machine \"gone\"","hint":"see hc machine ls"}}`)
		return 2
	default:
		f := fakecore.Serve(stdioConn{os.Stdin, os.Stdout}, fakecore.Hello{}, nil)
		<-f.Done()
	}
	return 0
}

// stdioConn is a net.Conn over standard input and output.
type stdioConn struct {
	io.Reader
	io.Writer
}

type stdioAddr struct{}

func (stdioAddr) Network() string { return "stdio" }
func (stdioAddr) String() string  { return "stdio" }

func (stdioConn) Close() error                     { return os.Stdout.Close() }
func (stdioConn) LocalAddr() net.Addr              { return stdioAddr{} }
func (stdioConn) RemoteAddr() net.Addr             { return stdioAddr{} }
func (stdioConn) SetDeadline(time.Time) error      { return nil }
func (stdioConn) SetReadDeadline(time.Time) error  { return nil }
func (stdioConn) SetWriteDeadline(time.Time) error { return nil }

// fakeInstall writes a herdr-core (or hc) script into dir that runs this
// test binary as a fake core.
func fakeInstall(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexec \"$HERDR_CORE_TESTBIN\" \"$@\"\n"), 0o700); err != nil { //nolint:gosec // the script must be executable
		t.Fatal(err)
	}
	return p
}

// fakeHost is the local machine with PATH and HOME set for a fake
// install, and the fake's switches.
func fakeHost(t *testing.T, path, home, argsFile string, extra ...string) *hostexec.Host {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append([]string{
		"PATH=" + path, "HOME=" + home, "HERDR_CORE_FAKE=1", "HERDR_CORE_TESTBIN=" + bin,
		"HERDR_CORE_FAKE_ARGS=" + argsFile,
	}, extra...)
	return hostexec.Local(hostexec.WithEnv(env...), hostexec.WithUnset("HC_SOCKET", "HC_SESSION", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME"))
}

func readArgs(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const sysPath = "/usr/bin:/bin"

func TestDialCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		install  func(t *testing.T, dir string) // dir is HOME
		path     func(dir string) string
		opts     []core.Option
		wantArgs string
	}{
		{
			name:     "herdr-core in PATH, with session and env",
			install:  func(t *testing.T, dir string) { t.Helper(); fakeInstall(t, filepath.Join(dir, "bin"), "herdr-core") },
			path:     func(dir string) string { return filepath.Join(dir, "bin") + ":" + sysPath },
			opts:     []core.Option{core.WithSession("work"), core.WithConnectEnv("X_TEST=yes")},
			wantArgs: "connect --session work|yes",
		},
		{
			name: "home install",
			install: func(t *testing.T, dir string) {
				t.Helper()
				fakeInstall(t, filepath.Join(dir, ".local", "bin"), "herdr-core")
			},
			path:     func(string) string { return sysPath },
			wantArgs: "connect|",
		},
		{
			name:     "hc in PATH",
			install:  func(t *testing.T, dir string) { t.Helper(); fakeInstall(t, filepath.Join(dir, "bin"), "hc") },
			path:     func(dir string) string { return filepath.Join(dir, "bin") + ":" + sysPath },
			wantArgs: "connect|",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tt.install(t, dir)
			args := filepath.Join(dir, "args")
			host := fakeHost(t, tt.path(dir), dir, args)
			c, err := core.DialCommand(t.Context(), host, tt.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if c.Hello().Core.Name != "fake" {
				t.Fatalf("%+v", c.Hello())
			}
			if err := c.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			if got := readArgs(t, args); got != tt.wantArgs {
				t.Fatalf("args %q, want %q", got, tt.wantArgs)
			}
		})
	}
}

func TestDialCommandConnectCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := fakeInstall(t, dir, "custom")
	args := filepath.Join(dir, "args")
	host := fakeHost(t, sysPath, dir, args)
	c, err := core.DialCommand(t.Context(), host, core.WithConnectCommand(script, "connect", "--x"), core.WithSession("ignored"))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if got := readArgs(t, args); got != "connect --x|" {
		t.Fatalf("args %q", got)
	}
}

func TestDialCommandNotInstalled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	host := fakeHost(t, dir+":"+sysPath, dir, "")
	if _, err := core.DialCommand(t.Context(), host); !errors.Is(err, hostexec.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestDialCommandInvalid(t *testing.T) {
	t.Parallel()
	host := fakeHost(t, sysPath, t.TempDir(), "")
	for _, opts := range [][]core.Option{
		{core.WithSession("a/b")},
		{core.WithConnectEnv("novalue")},
		{core.WithConnectEnv("=x")},
	} {
		if _, err := core.DialCommand(t.Context(), host, opts...); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("err = %v", err)
		}
	}
}

func TestDialCommandNoAutostart(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	fakeInstall(t, filepath.Join(dir, "bin"), "herdr-core")
	path := filepath.Join(dir, "bin") + ":" + sysPath
	sock := filepath.Join(dir, "run", "herdr-core", "work.sock")

	// Resolved through XDG_RUNTIME_DIR on the target: nothing there yet.
	host := fakeHost(t, path, dir, "", "XDG_RUNTIME_DIR="+filepath.Join(dir, "run"))
	if _, err := core.DialCommand(t.Context(), host, core.WithNoAutostart(), core.WithSession("work")); !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("missing: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := core.DialCommand(t.Context(), host, core.WithNoAutostart(), core.WithSession("work"))
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	_ = c.Close()

	// The connect environment overrides the target's, and the session
	// comes from HC_SESSION there.
	other := fakeHost(t, path, dir, "", "HC_SESSION=work")
	if _, err := core.DialCommand(t.Context(), other, core.WithNoAutostart()); !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("state dir: %v", err)
	}
	c, err = core.DialCommand(t.Context(), other, core.WithNoAutostart(), core.WithConnectEnv("HC_SOCKET="+sock))
	if err != nil {
		t.Fatalf("HC_SOCKET from connect env: %v", err)
	}
	_ = c.Close()

	// A config.toml on the target names the socket.
	cfg := filepath.Join(dir, "cfg")
	if err := os.MkdirAll(filepath.Join(cfg, "herdr-core"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "herdr-core", "config.toml"), []byte("socket = '"+sock+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	viaConfig := fakeHost(t, path, dir, "", "XDG_CONFIG_HOME="+cfg)
	c, err = core.DialCommand(t.Context(), viaConfig, core.WithNoAutostart())
	if err != nil {
		t.Fatalf("config socket: %v", err)
	}
	_ = c.Close()
}

// TestDialCommandNoAutostartTransportFailure checks that a failed SSH
// connection is reported as hostexec's transport error, not as a core
// that is not running.
func TestDialCommandNoAutostartTransportFailure(t *testing.T) {
	t.Parallel()
	ssh := filepath.Join(t.TempDir(), "ssh")
	script := "#!/bin/sh\necho 'Permission denied (publickey).' >&2\nexit 255\n"
	if err := os.WriteFile(ssh, []byte(script), 0o700); err != nil { //nolint:gosec // an executable fake ssh
		t.Fatal(err)
	}
	host, err := hostexec.SSH("fake.example.com", hostexec.WithSSHBinary(ssh), hostexec.WithoutMultiplexing())
	if err != nil {
		t.Fatal(err)
	}
	_, err = core.DialCommand(t.Context(), host, core.WithNoAutostart())
	if err == nil {
		t.Fatal("DialCommand succeeded over a failing transport")
	}
	if _, ok := errors.AsType[*hostexec.TransportError](err); !ok {
		t.Errorf("err = %v, want a *hostexec.TransportError", err)
	}
	if !errors.Is(err, hostexec.ErrAuth) {
		t.Errorf("err = %v, want hostexec.ErrAuth", err)
	}
	if errors.Is(err, core.ErrNotRunning) {
		t.Errorf("err = %v, a transport failure must not read as ErrNotRunning", err)
	}
}

// TestDialCommandNoAutostartExitIsNotRunning checks that a genuine
// non-zero exit of the endpoint check still means no core is running.
func TestDialCommandNoAutostartExitIsNotRunning(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	fakeInstall(t, filepath.Join(dir, "bin"), "herdr-core")
	host := fakeHost(t, filepath.Join(dir, "bin")+":"+sysPath, dir, "", "XDG_RUNTIME_DIR="+filepath.Join(dir, "run"))
	_, err := core.DialCommand(t.Context(), host, core.WithNoAutostart(), core.WithSession("work"))
	if !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("err = %v, want ErrNotRunning", err)
	}
	if _, ok := errors.AsType[*hostexec.TransportError](err); ok {
		t.Errorf("err = %v, an exit status is not a transport failure", err)
	}
}
