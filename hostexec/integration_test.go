//go:build integration

package hostexec_test

// Integration tests against real targets. They run only with
// -tags integration and only for the targets named in the environment:
//
//	HOSTEXEC_DOCKER_IMAGE      start throwaway Docker containers from this image
//	HOSTEXEC_PODMAN_IMAGE      the same with Podman
//	HOSTEXEC_DOCKER_CONTAINER  use this running Docker container
//	HOSTEXEC_PODMAN_CONTAINER  use this running Podman container
//	HOSTEXEC_SSH_DEST          use this SSH destination (key-based login)
//
// For example:
//
//	HOSTEXEC_DOCKER_IMAGE=alpine:3 go test -tags integration -run Integration .
//
// Targets need a POSIX userland (BusyBox is enough). Containers started
// here are removed when the test ends, also on failure.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// target is a real Host to test, with what it can do.
type target struct {
	name      string
	host      *hostexec.Host
	engine    string // "docker" or "podman" for containers
	container string // container name, for engine checks
	linux     bool   // /proc and BusyBox or GNU stat are available
}

func integrationTargets(t *testing.T) []target {
	t.Helper()
	var targets []target
	for _, e := range []struct {
		engine string
		kind   hostexec.Engine
	}{{"docker", hostexec.EngineDocker}, {"podman", hostexec.EnginePodman}} {
		if image := os.Getenv("HOSTEXEC_" + strings.ToUpper(e.engine) + "_IMAGE"); image != "" {
			name := "hostexec-it-" + strings.ToLower(rand.Text()[:10])
			t.Cleanup(func() { forceRemove(e.engine, name) })
			h, err := hostexec.StartContainer(t.Context(), e.kind, image, hostexec.WithContainerName(name))
			if err != nil {
				t.Fatalf("start %s container: %v", e.engine, err)
			}
			t.Cleanup(func() { _ = h.Close() })
			targets = append(targets, target{name: e.engine + "-start", host: h, engine: e.engine, container: name, linux: true})
		}
		if c := os.Getenv("HOSTEXEC_" + strings.ToUpper(e.engine) + "_CONTAINER"); c != "" {
			var h *hostexec.Host
			var err error
			if e.kind == hostexec.EngineDocker {
				h, err = hostexec.Docker(c)
			} else {
				h, err = hostexec.Podman(c)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Close() })
			targets = append(targets, target{name: e.engine, host: h, engine: e.engine, container: c, linux: true})
		}
	}
	if dest := os.Getenv("HOSTEXEC_SSH_DEST"); dest != "" {
		h, err := hostexec.SSH(dest)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		targets = append(targets, target{name: "ssh", host: h})
	}
	if len(targets) == 0 {
		t.Skip("no integration target configured (see integration_test.go)")
	}
	return targets
}

// forceRemove removes a container this test started, whatever happened.
func forceRemove(engine, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = exec.CommandContext(ctx, engine, "rm", "-f", name).Run()
}

func TestIntegration(t *testing.T) {
	t.Parallel()
	for _, tg := range integrationTargets(t) {
		t.Run(tg.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			h := tg.host
			if err := h.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			t.Run("env", func(t *testing.T) { itEnv(ctx, t, h) })
			t.Run("args", func(t *testing.T) { itArgs(ctx, t, h) })
			t.Run("exit", func(t *testing.T) { itExit(ctx, t, h) })
			t.Run("large io", func(t *testing.T) { itLargeIO(ctx, t, h) })
			t.Run("files", func(t *testing.T) { itFiles(ctx, t, h, tg.linux) })
			t.Run("signal group", func(t *testing.T) { itSignalGroup(ctx, t, h, false) })
			t.Run("cancel group", func(t *testing.T) { itSignalGroup(ctx, t, h, true) })
			t.Run("dial", func(t *testing.T) { itDial(ctx, t, h) })
			t.Run("via", func(t *testing.T) { itVia(ctx, t, h) })
			if tg.engine != "" {
				t.Run("secret not in argv", func(t *testing.T) { itSecretArgv(ctx, t, h) })
				t.Run("user", func(t *testing.T) { itUser(ctx, t, tg) })
			}
		})
	}
}

func itEnv(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	value := "line1\nline2 'q' \"dq\" $HOME `id` \\ é\t;|&"
	// env, not ${HOSTNAME-...}: some shells (BusyBox ash) define HOSTNAME
	// themselves without exporting it.
	cmd := h.Command("sh", "-c", `printf '%s|%s|%s|%s' "$HX_V" "${HX_EMPTY-unset}" "$(env | grep -c '^HOSTNAME=')" "$HOME"`)
	cmd.Env = []string{"HX_V=" + value, "HX_EMPTY=", "HOME=/hx-home"}
	cmd.Unset = []string{"HOSTNAME"}
	out, err := cmd.Output(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := value + "||0|/hx-home"; string(out) != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
}

func itArgs(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	args := []string{"", " ", "-n", "--", "a b", "it's", "$(id)", "*", "~", "x=y", "é", "\n"}
	out, err := h.Command("printf", append([]string{`%s\0`}, args...)...).Output(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(args, "\x00") + "\x00"; string(out) != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
	cmd := h.Command("pwd")
	cmd.Dir = "/"
	if out, err := cmd.Output(ctx); err != nil || string(out) != "/\n" {
		t.Errorf("pwd in /: %q, %v", out, err)
	}
	cmd = h.Command("cat")
	cmd.Stdin = strings.NewReader("hello")
	if out, err := cmd.Output(ctx); err != nil || string(out) != "hello" {
		t.Errorf("cat: %q, %v", out, err)
	}
}

func itExit(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	err := h.Command("sh", "-c", "echo oops >&2; exit 7").Run(ctx)
	ee, ok := errors.AsType[*hostexec.ExitError](err)
	if !ok || ee.Code != 7 {
		t.Errorf("exit 7: %v", err)
	}
	_, err = h.Command("sh", "-c", "echo oops >&2; exit 7").Output(ctx)
	if ee, ok := errors.AsType[*hostexec.ExitError](err); !ok || string(ee.Stderr) != "oops\n" {
		t.Errorf("Output stderr: %v", err)
	}
	if err := h.Command("hostexec-no-such-program").Run(ctx); !errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("missing program: %v", err)
	}
	cmd := h.Command("true")
	cmd.Dir = "/hostexec-no-such-dir"
	if err := cmd.Run(ctx); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing dir: %v", err)
	}
	if p, err := h.LookPath(ctx, "sh"); err != nil || path.Base(p) != "sh" {
		t.Errorf("LookPath(sh) = %q, %v", p, err)
	}
	err = h.Command("sh", "-c", "kill -TERM $$").Run(ctx)
	t.Logf("death by SIGTERM reports %v", err)
}

func itLargeIO(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	data := make([]byte, 1<<20)
	_, _ = rand.Read(data)
	cmd := h.Command("cat")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output(ctx)
	if err != nil || !bytes.Equal(out, data) {
		t.Errorf("cat of 1 MiB: %d bytes, %v", len(out), err)
	}
}

func itFiles(ctx context.Context, t *testing.T, h *hostexec.Host, linux bool) {
	t.Helper()
	dir, err := h.MkdirTemp(ctx, "", "hostexec-it-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.RemoveAll(context.WithoutCancel(ctx), dir) })

	data := make([]byte, 300<<10)
	_, _ = rand.Read(data)
	if err := h.WriteFile(ctx, dir+"/blob", data, 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := h.ReadFile(ctx, dir+"/blob"); err != nil || !bytes.Equal(got, data) {
		t.Errorf("ReadFile: %d bytes, %v", len(got), err)
	}
	tree := fstest.MapFS{
		"settings.json":           {Data: []byte("{}"), Mode: 0o644},
		".credentials.json":       {Data: []byte("secret"), Mode: 0o600},
		"bin/run":                 {Data: []byte("#!/bin/sh\necho ran\n"), Mode: 0o755},
		"name with space/é 'q'":   {Data: []byte("odd")},
		"empty":                   {Mode: fs.ModeDir | 0o755},
		"projects/a/b/c/deep.txt": {Data: []byte("deep"), Mode: 0o444},
	}
	if err := h.WriteFS(ctx, dir+"/cfg", tree); err != nil {
		t.Fatal(err)
	}
	if out, err := h.Command(dir + "/cfg/bin/run").Output(ctx); err != nil || string(out) != "ran\n" {
		t.Errorf("run written script: %q, %v", out, err)
	}
	if err := h.WriteFS(ctx, dir+"/cfg", tree); !errors.Is(err, os.ErrExist) {
		t.Errorf("second WriteFS: %v", err)
	}
	if err := h.MkdirAll(ctx, dir+"/x/y/z", 0o750); err != nil {
		t.Fatal(err)
	}
	if !linux {
		return
	}
	out, err := h.Command("sh", "-c", `cd "$1" && stat -c '%a %n' cfg cfg/settings.json cfg/.credentials.json cfg/bin/run "cfg/name with space/é 'q'" cfg/empty cfg/projects/a cfg/projects/a/b/c/deep.txt blob x/y/z`, "sh", dir).Output(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := "700 cfg\n644 cfg/settings.json\n600 cfg/.credentials.json\n755 cfg/bin/run\n600 cfg/name with space/é 'q'\n755 cfg/empty\n700 cfg/projects/a\n444 cfg/projects/a/b/c/deep.txt\n640 blob\n750 x/y/z\n"
	if string(out) != want {
		t.Errorf("modes:\n%s\nwant:\n%s", out, want)
	}
	if resolved, err := h.RealPath(ctx, dir+"/cfg/bin/../settings.json"); err != nil || resolved != dir+"/cfg/settings.json" {
		t.Errorf("RealPath = %q, %v", resolved, err)
	}
}

// itSignalGroup checks that Signal, or cancellation with CancelSignal,
// reaches a child of the program: the child is killed by the signal and
// the program, which traps it, reports the child's status.
func itSignalGroup(ctx context.Context, t *testing.T, h *hostexec.Host, cancel bool) {
	t.Helper()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := h.Command("sh", "-c", `sleep 300 & p=$!
trap 'wait $p; echo "child $?"; exit 0' TERM
echo ready
wait $p
echo "not signaled"`)
	cmd.CancelSignal = syscall.SIGTERM
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(stdout)
	if line, err := r.ReadString('\n'); line != "ready\n" {
		t.Fatalf("ready: %q, %v", line, err)
	}
	if cancel {
		stop()
	} else if err := cmd.Signal(ctx, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(r)
	err = cmd.Wait()
	if string(rest) != "child 143\n" {
		t.Errorf("after SIGTERM to the group: %q (Wait: %v)", rest, err)
	}
	if cancel && !errors.Is(err, context.Canceled) {
		t.Errorf("Wait after cancel = %v", err)
	}
	if !cancel && err != nil {
		t.Errorf("Wait = %v", err)
	}
	if err := cmd.Signal(ctx, syscall.SIGTERM); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("Signal after exit = %v", err)
	}
}

func itDial(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	conn, err := h.DialCommand(ctx, "cat")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "ping\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(conn).ReadString('\n'); line != "ping\n" {
		t.Errorf("echo: %q, %v", line, err)
	}
	if err := conn.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// itVia runs a shell line through Via the way herdr-core does:
// sh -c '<via> "$1"' sh <line>.
func itVia(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	via, err := h.Via()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("via: %s", via)
	line := `printf '%s|' "$0" ok 'two words'`
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", via+` "$1"`, "sh", line).Output() //nolint:gosec // the command line under test
	if err != nil {
		t.Fatalf("via: %v", err)
	}
	if !strings.HasSuffix(string(out), "|ok|two words|") {
		t.Errorf("via output %q", out)
	}
}

// itSecretArgv checks that an environment value appears neither in the
// target's process arguments nor in the local engine client's.
func itSecretArgv(ctx context.Context, t *testing.T, h *hostexec.Host) {
	t.Helper()
	secret := "hx-secret-" + rand.Text()
	cmd := h.Command("sh", "-c", "echo ready; cat")
	cmd.Env = []string{"HX_SECRET=" + secret}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "ready\n" {
		t.Fatalf("ready: %q, %v", line, err)
	}
	remote, err := h.Command("sh", "-c", `cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' ' '`).Output(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local, err := exec.CommandContext(ctx, "ps", "-A", "-ww", "-o", "args").Output()
	if err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(remote, []byte(secret)) {
		t.Error("secret visible in the target's process arguments")
	}
	if bytes.Contains(local, []byte(secret)) {
		t.Error("secret visible in local process arguments")
	}
}

// itUser checks WithUser: programs run as that user and files written
// belong to them.
func itUser(ctx context.Context, t *testing.T, tg target) {
	t.Helper()
	var h *hostexec.Host
	var err error
	if tg.engine == "docker" {
		h, err = hostexec.Docker(tg.container, hostexec.WithUser("nobody"))
	} else {
		h, err = hostexec.Podman(tg.container, hostexec.WithUser("nobody"))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if out, err := h.Command("id", "-un").Output(ctx); err != nil || string(out) != "nobody\n" {
		t.Fatalf("id -un: %q, %v", out, err)
	}
	dir, err := h.MkdirTemp(ctx, "", "hostexec-user-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.RemoveAll(context.WithoutCancel(ctx), dir) }()
	if err := h.WriteFile(ctx, dir+"/f", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteFS(ctx, dir+"/tree", fstest.MapFS{"a/b": {Data: []byte("y"), Mode: 0o644}}); err != nil {
		t.Fatal(err)
	}
	out, err := h.Command("stat", "-c", "%U %a %n", dir, dir+"/f", dir+"/tree", dir+"/tree/a", dir+"/tree/a/b").Output(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"nobody 700 " + dir,
		"nobody 600 " + dir + "/f",
		"nobody 700 " + dir + "/tree",
		"nobody 700 " + dir + "/tree/a",
		"nobody 644 " + dir + "/tree/a/b",
	}, "\n") + "\n"
	if string(out) != want {
		t.Errorf("ownership:\n%s\nwant:\n%s", out, want)
	}

	// nobody may not write to / or read /etc/shadow.
	_, readErr := h.ReadFile(ctx, "/etc/shadow")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"writefile", h.WriteFile(ctx, "/hostexec-denied", []byte("x"), 0o600)},
		{"mkdirall", h.MkdirAll(ctx, "/hostexec-denied/a", 0o700)},
		{"readfile", readErr},
	} {
		if !errors.Is(tc.err, fs.ErrPermission) {
			t.Errorf("%s as nobody: %v, want fs.ErrPermission", tc.name, tc.err)
		}
	}
}

// TestIntegrationStartContainerCleanup checks that Close removes a
// container that StartContainer started.
func TestIntegrationStartContainerCleanup(t *testing.T) {
	t.Parallel()
	image := os.Getenv("HOSTEXEC_DOCKER_IMAGE")
	if image == "" {
		t.Skip("HOSTEXEC_DOCKER_IMAGE not set")
	}
	ctx := t.Context()
	name := "hostexec-it-" + strings.ToLower(rand.Text()[:10])
	t.Cleanup(func() { forceRemove("docker", name) })
	h, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, image,
		hostexec.WithContainerName(name), hostexec.WithNetwork("none"))
	if err != nil {
		t.Fatal(err)
	}
	if h.String() != "docker:"+name {
		t.Errorf("String = %q, want docker:%s", h, name)
	}
	if out, err := h.Command("cat", "/proc/1/comm").Output(ctx); err != nil {
		t.Errorf("PID 1: %v", err)
	} else {
		t.Logf("PID 1 is %s", strings.TrimSpace(string(out)))
	}
	// A program still running when Close removes the container is
	// killed: the engine client exits 137.
	running := h.Command("sleep", "100")
	stdout, err := running.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, stdout)
	if ee, ok := errors.AsType[*hostexec.ExitError](running.Wait()); !ok || ee.Code != 137 {
		t.Errorf("Wait after Close = %v, want exit status 137", ee)
	}
	if err := exec.CommandContext(ctx, "docker", "inspect", name).Run(); err == nil {
		t.Error("container still exists after Close")
	}
	if err := h.Command("true").Run(ctx); !errors.Is(err, hostexec.ErrClosed) {
		t.Errorf("Run after Close = %v", err)
	}

	if _, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, "hostexec-no-such-image:never", hostexec.WithRunArgs("--pull=never")); err == nil {
		t.Error("missing image started")
	}
}
