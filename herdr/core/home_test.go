//go:build unix

package core_test

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/hostexec"
)

func TestHomePathsAndEnv(t *testing.T) {
	t.Parallel()
	h := core.Home{Dir: "/tmp/hcX/", Session: "test"}
	p, err := h.Paths()
	if err != nil {
		t.Fatal(err)
	}
	want := core.HomePaths{
		Config:    "/tmp/hcX/config/herdr-core/config.toml",
		Templates: "/tmp/hcX/config/herdr-core/templates",
		State:     "/tmp/hcX/state/herdr-core/test",
		Socket:    "/tmp/hcX/run/herdr-core/test.sock",
	}
	if p != want {
		t.Fatalf("paths %+v", p)
	}
	env, err := h.Env()
	if err != nil {
		t.Fatal(err)
	}
	wantEnv := []string{
		"XDG_CONFIG_HOME=/tmp/hcX/config", "XDG_STATE_HOME=/tmp/hcX/state", "XDG_RUNTIME_DIR=/tmp/hcX/run",
		"HC_SESSION=test", "HC_SOCKET=/tmp/hcX/run/herdr-core/test.sock",
	}
	if !slices.Equal(env, wantEnv) {
		t.Fatalf("env %q", env)
	}
	if got := h.Unset(); !slices.Contains(got, "HC_TERMINAL_ID") || !slices.Contains(got, "HC_TERMINAL_SOCKET") {
		t.Fatalf("unset %q", got)
	}
	// The resolved socket matches what hc would resolve from that env.
	lookup := func(k string) (string, bool) {
		for _, kv := range env {
			if name, v, _ := strings.Cut(kv, "="); name == k {
				return v, true
			}
		}
		return "", false
	}
	if s, err := core.SocketPath("", lookup); err != nil || s != want.Socket {
		t.Fatalf("SocketPath %q %v", s, err)
	}

	h.Socket = "/s/x.sock"
	if p, err := h.Paths(); err != nil || p.Socket != "/s/x.sock" {
		t.Fatalf("explicit socket %+v %v", p, err)
	}
	cli, err := h.CLI(nil)
	if err != nil || !slices.Contains(cli.Env, "HC_SOCKET=/s/x.sock") || len(cli.Unset) == 0 {
		t.Fatalf("cli %+v %v", cli, err)
	}
}

// TestHomeUnsetStripsInheritedHC is not parallel: it sets HC_* variables in
// this process.
func TestHomeUnsetStripsInheritedHC(t *testing.T) {
	t.Setenv("HC_CUSTOM_FLAG", "1")
	t.Setenv("HC_SESSION", "operator")
	got := core.Home{Dir: "/tmp/x", Session: "s"}.Unset()
	for _, name := range []string{"HC_CUSTOM_FLAG", "HC_SESSION", "HC_SOCKET", "HC_TERMINAL_ID", "HC_TERMINAL_SOCKET"} {
		if !slices.Contains(got, name) {
			t.Errorf("%s not unset: %q", name, got)
		}
	}
	if !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Errorf("not sorted and unique: %q", got)
	}
}

func TestHomeInvalid(t *testing.T) {
	t.Parallel()
	for _, h := range []core.Home{
		{Dir: "/tmp/x", Session: "default"},
		{Dir: "/tmp/x", Session: " default "},
		{Dir: "/tmp/x"},
		{Dir: "/tmp/x", Session: "a/b"},
		{Dir: "rel", Session: "s"},
	} {
		if _, err := h.Paths(); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v paths: %v", h, err)
		}
		if _, err := h.Env(); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v env: %v", h, err)
		}
		if _, err := h.CLI(nil); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v cli: %v", h, err)
		}
		if _, err := h.Dial(t.Context()); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v dial: %v", h, err)
		}
		if err := h.Write(t.Context(), nil, core.Config{}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v write: %v", h, err)
		}
		if err := h.WriteTemplate(t.Context(), nil, core.Template{Name: "x", Command: "c"}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v write template: %v", h, err)
		}
	}
	long := core.Home{Dir: "/" + strings.Repeat("d", 100), Session: "s"}
	if _, err := long.Paths(); !errors.Is(err, core.ErrSocketPath) {
		t.Errorf("long: %v", err)
	}
	if _, err := long.Env(); !errors.Is(err, core.ErrSocketPath) {
		t.Errorf("long env: %v", err)
	}
}

// TestHomeSocketLimitFollowsHost checks that a Home on another host is
// not held to this machine's socket path limit: hc on that host checks
// its own.
func TestHomeSocketLimitFollowsHost(t *testing.T) {
	t.Parallel()
	long := core.Home{Dir: "/" + strings.Repeat("d", 100), Session: "s"}
	remote, err := hostexec.Docker("box", hostexec.WithEngineBinary(filepath.Join(t.TempDir(), "no-engine")))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		host    *hostexec.Host
		limited bool
	}{
		{name: "nil is this machine", host: nil, limited: true},
		{name: "local host", host: hostexec.Local(), limited: true},
		{name: "zero host is local", host: &hostexec.Host{}, limited: true},
		{name: "remote host", host: remote, limited: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cli, err := long.CLI(tt.host)
			if got := errors.Is(err, core.ErrSocketPath); got != tt.limited {
				t.Fatalf("CLI: %v, want ErrSocketPath %v", err, tt.limited)
			}
			if !tt.limited {
				if err != nil {
					t.Fatalf("CLI: %v", err)
				}
				want := "HC_SOCKET=" + long.Dir + "/run/herdr-core/s.sock"
				if !slices.Contains(cli.Env, want) {
					t.Fatalf("env %q lacks %q", cli.Env, want)
				}
			}
			err = long.Write(t.Context(), tt.host, core.Config{})
			if got := errors.Is(err, core.ErrSocketPath); got != tt.limited {
				t.Fatalf("Write: %v, want ErrSocketPath %v", err, tt.limited)
			}
			err = long.WriteTemplate(t.Context(), tt.host, core.Template{Name: "x", Command: "c"})
			if got := errors.Is(err, core.ErrSocketPath); got != tt.limited {
				t.Fatalf("WriteTemplate: %v, want ErrSocketPath %v", err, tt.limited)
			}
		})
	}
}

func TestHomeWriteAndDial(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	h := core.Home{Dir: dir, Session: "t"}
	if err := h.Write(t.Context(), nil, core.Config{Notes: new(false)}); err != nil {
		t.Fatal(err)
	}
	p, _ := h.Paths()
	got, err := os.ReadFile(p.Config)
	if err != nil || string(got) != "notes = false\n" {
		t.Fatalf("config %q %v", got, err)
	}
	if fi, err := os.Stat(p.Config); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v %v", fi.Mode(), err)
	}
	if err := h.WriteTemplate(t.Context(), nil, core.Template{Name: "rev", Command: "sh", Body: "hi"}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(p.Templates, "rev.md")); err != nil || !strings.Contains(string(b), "command: sh") {
		t.Fatalf("template %q %v", b, err)
	}
	if err := h.WriteTemplate(t.Context(), nil, core.Template{Name: ".x", Command: "sh"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("bad name: %v", err)
	}
	if err := h.WriteTemplate(t.Context(), nil, core.Template{Name: "x"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("no command: %v", err)
	}
	if err := h.Write(t.Context(), nil, core.Config{Shell: []string{}}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("bad config: %v", err)
	}

	if _, err := h.Dial(t.Context()); !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("dial before start: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(p.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", p.Socket)
	if err != nil {
		t.Fatal(err)
	}
	serveFake(t, l, nil)
	c, err := h.Dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
}
