package hostexec_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/aurimasniekis/go-x/hostexec"
)

const bootstrap = `IFS= read -r n && s=$(dd bs=1 count="$n" 2>/dev/null) && eval "$s"`

func TestContainerArgv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		engine string
		opts   []hostexec.ContainerOption
		want   []string
	}{
		{"docker", "docker", nil, []string{"exec", "-i", "web", "/bin/sh", "-c", bootstrap}},
		{"podman", "podman", nil, []string{"exec", "-i", "web", "/bin/sh", "-c", bootstrap}},
		{"options", "docker", []hostexec.ContainerOption{
			hostexec.WithEngineArgs("--context", "ctx"),
			hostexec.WithUser("1000:1000"),
		}, []string{"--context", "ctx", "exec", "-i", "-u", "1000:1000", "web", "/bin/sh", "-c", bootstrap}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			var h *hostexec.Host
			if tt.engine == "docker" {
				h = w.docker(t, tt.opts...)
			} else {
				h = w.podman(t, tt.opts...)
			}
			cmd := h.Command("true")
			cmd.Env = []string{"SECRET=hx-secret-value"}
			if err := cmd.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			logged := w.logged(t, tt.engine)
			if len(logged) != 1 || !slices.Equal(logged[0], tt.want) {
				t.Errorf("argv\ngot  %q\nwant %q", logged, tt.want)
			}
			if h.String() != tt.engine+":web" {
				t.Errorf("String = %q", h)
			}
			via, err := h.Via()
			wantVia := w.bin(tt.engine) + " " + strings.Join(tt.want[:len(tt.want)-1], " ")
			if err != nil || via != wantVia {
				t.Errorf("Via = %q, %v; want %q", via, err, wantVia)
			}
		})
	}
}

func TestContainerFailures(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(t, "exec-fail")
	h := w.docker(t)
	for _, err := range []error{h.Connect(t.Context()), h.Command("true").Run(t.Context())} {
		te, ok := errors.AsType[*hostexec.TransportError](err)
		if !ok || te.Op != "start" || !strings.Contains(te.Stderr, "is not running") {
			t.Errorf("got %v", err)
		}
	}
	h, err := hostexec.Docker("web", hostexec.WithEngineBinary("/hostexec/no/docker"))
	if err != nil {
		t.Fatal(err)
	}
	err = h.Command("true").Run(t.Context())
	if _, ok := errors.AsType[*hostexec.TransportError](err); !ok || errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("missing docker: %v", err)
	}
}

func TestStartContainer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		opts   []hostexec.StartOption
		args   []string
		str    string
		engine hostexec.Engine
	}{
		{
			"defaults", nil,
			[]string{"run", "-d", "--rm", "--init", "alpine", "sleep", "infinity"},
			"docker:0123456789ab", hostexec.EngineDocker,
		},
		{
			"options",
			[]hostexec.StartOption{
				hostexec.WithContainerName("hx-test"),
				hostexec.WithNetwork("none"),
				hostexec.WithVolume("/a:/b:ro"),
				hostexec.WithRunArgs("--memory", "1g"),
				hostexec.WithEngineArgs("--log-level", "error"),
				hostexec.WithUser("nobody"),
			},
			[]string{"--log-level", "error", "run", "-d", "--rm", "--init", "--name", "hx-test", "--network", "none", "-v", "/a:/b:ro", "--memory", "1g", "alpine", "sleep", "infinity"},
			"podman:hx-test", hostexec.EnginePodman,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			bin := w.bin(tt.engine.String())
			opts := append([]hostexec.StartOption{hostexec.WithEngineBinary(bin)}, tt.opts...)
			h, err := hostexec.StartContainer(t.Context(), tt.engine, "alpine", opts...)
			if err != nil {
				t.Fatal(err)
			}
			if h.String() != tt.str {
				t.Errorf("String = %q, want %q", h, tt.str)
			}
			if out, err := h.Command(w.helper, "exit", "0").Output(t.Context()); err != nil || string(out) != "out" {
				t.Errorf("command: %q, %v", out, err)
			}
			marker := filepath.Join(w.dir, "container-"+fakeContainerID)
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("container not started: %v", err)
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("container not removed: %v", err)
			}
			logged := w.logged(t, tt.engine.String())
			if !slices.Equal(logged[0], tt.args) {
				t.Errorf("run argv\ngot  %q\nwant %q", logged[0], tt.args)
			}
			last := logged[len(logged)-1]
			if !slices.Equal(last[len(last)-3:], []string{"rm", "-f", fakeContainerID}) {
				t.Errorf("close argv %q", last)
			}
			if err := h.Close(); err != nil {
				t.Errorf("second Close: %v", err)
			}
			if h.String() != tt.str {
				t.Errorf("String after Close = %q, want %q", h, tt.str)
			}
		})
	}
}

// TestStartContainerMissingClient checks that a missing engine client is
// a TransportError, not ErrNotFound, in StartContainer and in Close, as
// for Docker and Podman Hosts.
func TestStartContainerMissingClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		engine hostexec.Engine
		opts   func(tb testing.TB, w *world) []hostexec.StartOption
		host   string
	}{
		{"unnamed", hostexec.EngineDocker, nil, "docker"},
		{"named", hostexec.EnginePodman, func(testing.TB, *world) []hostexec.StartOption {
			return []hostexec.StartOption{hostexec.WithContainerName("hx")}
		}, "podman:hx"},
		{"engine over ssh", hostexec.EngineDocker, func(tb testing.TB, w *world) []hostexec.StartOption {
			tb.Helper()
			return []hostexec.StartOption{hostexec.WithEngineHost(w.ssh(tb))}
		}, "docker@ssh:box"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			opts := []hostexec.StartOption{hostexec.WithEngineBinary("/hostexec/no/engine")}
			if tt.opts != nil {
				opts = append(opts, tt.opts(t, w)...)
			}
			_, err := hostexec.StartContainer(t.Context(), tt.engine, "alpine", opts...)
			te, ok := errors.AsType[*hostexec.TransportError](err)
			if !ok || te.Op != "start" || te.Host != tt.host || errors.Is(err, hostexec.ErrNotFound) {
				t.Errorf("got %v (%+v)", err, te)
			}
		})
	}

	w := newWorld(t)
	h, err := hostexec.StartContainer(t.Context(), hostexec.EngineDocker, "alpine",
		hostexec.WithEngineBinary(w.bin("docker")), hostexec.WithContainerName("hx"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(w.bin("docker")); err != nil {
		t.Fatal(err)
	}
	err = h.Close()
	if te, ok := errors.AsType[*hostexec.TransportError](err); !ok || te.Op != "close" || te.Host != "docker:hx" || errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("Close = %v", err)
	}
}

// TestSignalUnreachable checks that Signal returns a TransportError with
// Op "signal" when the target cannot be reached to deliver it.
func TestSignalUnreachable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		sw     string
		new    func(tb testing.TB, w *world) *hostexec.Host
		host   string
		stderr string
	}{
		{"ssh", "unreachable", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.ssh(tb)
		}, "ssh:box", "Connection refused"},
		{"ssh nomux", "unreachable", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.ssh(tb, hostexec.WithoutMultiplexing())
		}, "ssh:box", "Connection refused"},
		{"docker", "exec-fail", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.docker(tb)
		}, "docker:web", "is not running"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			h := tt.new(t, w)
			cmd, r, _ := startReady(t, w, h, "signal", nil)
			w.set(t, tt.sw)
			err := cmd.Signal(t.Context(), syscall.SIGTERM)
			te, ok := errors.AsType[*hostexec.TransportError](err)
			if !ok || te.Op != "signal" || te.Host != tt.host || !strings.Contains(te.Stderr, tt.stderr) {
				t.Errorf("Signal = %v (%+v)", err, te)
			}
			if _, ok := errors.AsType[*hostexec.ExitError](err); ok {
				t.Errorf("Signal = %v matches ExitError", err)
			}
			if err := os.Remove(filepath.Join(w.dir, tt.sw)); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Signal(t.Context(), syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if line, _ := r.ReadString('\n'); line != "terminated\n" {
				t.Errorf("program got %q", line)
			}
			_ = cmd.Wait()
		})
	}
}

func TestStartContainerErrors(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(t, "run-fail")
	_, err := hostexec.StartContainer(t.Context(), hostexec.EngineDocker, "alpine", hostexec.WithEngineBinary(w.bin("docker")))
	if ee, ok := errors.AsType[*hostexec.ExitError](err); !ok || !strings.Contains(string(ee.Stderr), "Unable to find image") {
		t.Errorf("run failure: %v", err)
	}
	if _, ok := errors.AsType[*hostexec.TransportError](err); ok {
		t.Errorf("run failure is a TransportError: %v", err)
	}
	invalid := []struct {
		name   string
		engine hostexec.Engine
		image  string
		opts   []hostexec.StartOption
	}{
		{"engine", hostexec.Engine(7), "alpine", nil},
		{"image", hostexec.EngineDocker, "", nil},
		{"image option", hostexec.EngineDocker, "--privileged", nil},
		{"name", hostexec.EngineDocker, "alpine", []hostexec.StartOption{hostexec.WithContainerName("a b")}},
		{"binary", hostexec.EngineDocker, "alpine", []hostexec.StartOption{hostexec.WithEngineBinary("-x")}},
	}
	for _, tt := range invalid {
		if _, err := hostexec.StartContainer(t.Context(), tt.engine, tt.image, tt.opts...); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, "alpine", hostexec.WithEngineBinary(w.bin("docker"))); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestContainerInvalid(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "-x", "a b", "a\tb"} {
		if _, err := hostexec.Docker(name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Docker(%q) = %v", name, err)
		}
	}
	if _, err := hostexec.Podman("web", hostexec.WithUser("-u")); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("bad user: %v", err)
	}
	if got := hostexec.Engine(9).String(); got != "Engine(9)" {
		t.Errorf("Engine(9).String() = %q", got)
	}
}

func TestContainerOnSSH(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := w.docker(t, hostexec.WithEngineHost(w.ssh(t)), nil)
	if h.String() != "docker:web@ssh:box" {
		t.Errorf("String = %q", h)
	}
	if _, err := h.Via(); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Via: %v", err)
	}
	if _, err := hostexec.Local().Via(); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("local Via: %v", err)
	}
}

// TestCancelJoinsSignal cancels a program on a target where the command
// that delivers CancelSignal outlives the program. Wait must not return
// before that command has been stopped and reaped: nothing the Cmd
// started may still run, or start, once Wait returns.
func TestCancelJoinsSignal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		new  func(tb testing.TB, w *world) *hostexec.Host
	}{
		{"docker", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.docker(tb)
		}},
		{"docker over ssh", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.docker(tb, hostexec.WithEngineHost(w.ssh(tb)))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.set(t, "linger")
			h := tt.new(t, w)
			cmd, r, cancel := startReady(t, w, h, "signal", func(c *hostexec.Cmd) { c.CancelSignal = syscall.SIGTERM })
			cancel()
			if line, _ := r.ReadString('\n'); line != "terminated\n" {
				t.Errorf("program got %q", line)
			}
			if err := cmd.Wait(); !errors.Is(err, context.Canceled) {
				t.Errorf("Wait = %v, want context.Canceled", err)
			}
			execs := len(w.logged(t, "docker"))
			lingered, err := filepath.Glob(filepath.Join(w.dir, "linger-*"))
			if err != nil || len(lingered) == 0 {
				t.Fatalf("no signal command lingered: %v", err)
			}
			for _, f := range lingered {
				pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(f), "linger-"))
				if err != nil {
					t.Fatal(err)
				}
				if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
					t.Errorf("signal command %d still exists after Wait: %v", pid, err)
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			// The program and one command to signal it; canceling that
			// command must not start another.
			if execs != 2 {
				t.Errorf("docker ran %d times, want 2", execs)
			}
		})
	}
}
