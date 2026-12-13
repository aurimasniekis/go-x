//go:build unix

package core_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/endpoint"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
)

func envMap(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

func TestSocketPath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	tests := []struct {
		name    string
		session string
		vars    map[string]string
		want    string
		wantErr error
	}{
		{
			name: "session from HC_SESSION",
			vars: map[string]string{"HOME": home, "XDG_RUNTIME_DIR": "/r", "XDG_CONFIG_HOME": home, "HC_SESSION": " work "},
			want: "/r/herdr-core/work.sock",
		},
		{
			name:    "explicit session wins",
			session: "mine",
			vars:    map[string]string{"HOME": home, "XDG_RUNTIME_DIR": "/r", "XDG_CONFIG_HOME": home, "HC_SESSION": "work"},
			want:    "/r/herdr-core/mine.sock",
		},
		{
			name: "HC_SOCKET",
			vars: map[string]string{"HC_SOCKET": "/s.sock"},
			want: "/s.sock",
		},
		{
			name:    "bad session",
			session: "a/b",
			vars:    map[string]string{},
			wantErr: core.ErrInvalid,
		},
		{
			name:    "too long",
			vars:    map[string]string{"HC_SOCKET": "/" + strings.Repeat("x", 120)},
			wantErr: core.ErrSocketPath,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := core.SocketPath(tt.session, envMap(tt.vars))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("SocketPath = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestSocketPathReadsTheConfig(t *testing.T) {
	t.Parallel()
	cfg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg, "herdr-core"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "herdr-core", "config.toml"), []byte("socket = \"/cfg.sock\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := core.SocketPath("", envMap(map[string]string{"XDG_CONFIG_HOME": cfg, "HOME": "/h"}))
	if err != nil || got != "/cfg.sock" {
		t.Fatalf("%q %v", got, err)
	}
}

func listen(t *testing.T, network, addr string) (net.Listener, error) {
	t.Helper()
	var lc net.ListenConfig
	return lc.Listen(t.Context(), network, addr)
}

func tcpPort(t *testing.T, l net.Listener) int {
	t.Helper()
	a, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("address %v", l.Addr())
	}
	return a.Port
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hc") //nolint:usetesting // t.TempDir and a long $TMPDIR make Unix socket paths too long
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// serveFake accepts connections on l and serves a fake core on each,
// after hs (when not nil) succeeds.
func serveFake(t *testing.T, l net.Listener, hs func(net.Conn) error) {
	t.Helper()
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			if hs != nil {
				if err := hs(conn); err != nil {
					_ = conn.Close()
					continue
				}
			}
			fakecore.Serve(conn, fakecore.Hello{}, nil)
		}
	}()
}

func TestDialUnixSocket(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "default.sock")
	l, err := listen(t, "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	serveFake(t, l, nil)
	c, err := core.Dial(t.Context(), core.WithLookupEnv(envMap(map[string]string{"HC_SOCKET": sock})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.Hello().Core.Name != "fake" {
		t.Fatalf("%+v", c.Hello())
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	c2, err := core.DialSocket(t.Context(), link)
	if err != nil {
		t.Fatal(err)
	}
	_ = c2.Close()
}

func TestDialNotRunning(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	if _, err := core.DialSocket(t.Context(), filepath.Join(dir, "missing.sock")); !errors.Is(err, core.ErrNotRunning) {
		t.Errorf("missing: %v", err)
	}
	stale := filepath.Join(dir, "stale.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	_ = l.Close()
	if _, err := core.DialSocket(t.Context(), stale); !errors.Is(err, core.ErrNotRunning) {
		t.Errorf("stale: %v", err)
	}
	if _, err := core.Dial(t.Context(), core.WithSession("a/b")); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("bad session: %v", err)
	}
	target := filepath.Join(dir, "file")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	badLink := filepath.Join(dir, "badlink")
	if err := os.Symlink(target, badLink); err != nil {
		t.Fatal(err)
	}
	if _, err := core.DialSocket(t.Context(), badLink); !errors.Is(err, core.ErrEndpoint) {
		t.Errorf("link to a file: %v", err)
	}
}

func TestDialLoopbackRecord(t *testing.T) {
	t.Parallel()
	var secret [32]byte
	for i := range secret {
		secret[i] = byte(i * 7)
	}
	l, err := listen(t, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveFake(t, l, func(conn net.Conn) error {
		return endpoint.ServeHandshake(conn, secret, make([]byte, 16))
	})
	port := tcpPort(t, l)
	dir := shortTempDir(t)
	write := func(name, text string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}

	good := write("good", fmt.Sprintf("hc-tcp1 %d %s\n", port, hex.EncodeToString(secret[:])), 0o600)
	c, err := core.DialSocket(t.Context(), good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Hello().Core.Name != "fake" {
		t.Fatalf("%+v", c.Hello())
	}
	_ = c.Close()

	var wrong [32]byte
	wrongSecret := write("wrong", fmt.Sprintf("hc-tcp1 %d %s\n", port, hex.EncodeToString(wrong[:])), 0o600)
	if _, err := core.DialSocket(t.Context(), wrongSecret); !errors.Is(err, core.ErrEndpoint) {
		t.Errorf("wrong secret: %v", err)
	}
	loose := write("loose", fmt.Sprintf("hc-tcp1 %d %s\n", port, hex.EncodeToString(secret[:])), 0o600)
	if err := os.Chmod(loose, 0o640); err != nil { //nolint:gosec // the test needs a record others can read
		t.Fatal(err)
	}
	if _, err := core.DialSocket(t.Context(), loose); !errors.Is(err, core.ErrEndpoint) {
		t.Errorf("loose mode: %v", err)
	}
	garbage := write("garbage", "hello\n", 0o600)
	if _, err := core.DialSocket(t.Context(), garbage); !errors.Is(err, core.ErrEndpoint) {
		t.Errorf("garbage: %v", err)
	}

	// A record for a port nobody listens on.
	closed, err := listen(t, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := tcpPort(t, closed)
	_ = closed.Close()
	dead := write("dead", fmt.Sprintf("hc-tcp1 %d %s\n", deadPort, hex.EncodeToString(secret[:])), 0o600)
	if _, err := core.DialSocket(t.Context(), dead); !errors.Is(err, core.ErrNotRunning) {
		t.Errorf("dead port: %v", err)
	}
}
