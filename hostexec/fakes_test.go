package hostexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/aurimasniekis/go-x/hostexec"
)

// world is one test's private directory holding the fake programs and
// the logs they write.
type world struct {
	dir    string
	helper string // absolute path of the hxhelper program
}

// newWorld links the fake programs into a new temporary directory.
func newWorld(t *testing.T) *world {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ssh", "docker", "podman", "hxhelper"} {
		if err := os.Symlink(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return &world{dir: dir, helper: filepath.Join(dir, "hxhelper")}
}

// bin returns the path of a fake program.
func (w *world) bin(name string) string { return filepath.Join(w.dir, name) }

// set creates the switch file name, which changes how the fakes behave.
func (w *world) set(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// logged returns the argument lists a fake program recorded.
func (w *world) logged(t *testing.T, name string) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, name+".log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for line := range strings.Lines(string(data)) {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		out = append(out, args)
	}
	return out
}

// ssh returns an SSH Host that uses the fake ssh.
func (w *world) ssh(tb testing.TB, opts ...hostexec.SSHOption) *hostexec.Host {
	tb.Helper()
	h, err := hostexec.SSH("box", append([]hostexec.SSHOption{hostexec.WithSSHBinary(w.bin("ssh"))}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = h.Close() })
	return h
}

// docker returns a Docker Host that uses the fake docker.
func (w *world) docker(tb testing.TB, opts ...hostexec.ContainerOption) *hostexec.Host {
	tb.Helper()
	h, err := hostexec.Docker("web", append([]hostexec.ContainerOption{hostexec.WithEngineBinary(w.bin("docker"))}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = h.Close() })
	return h
}

// podman returns a Podman Host that uses the fake podman.
func (w *world) podman(tb testing.TB, opts ...hostexec.ContainerOption) *hostexec.Host {
	tb.Helper()
	h, err := hostexec.Podman("web", append([]hostexec.ContainerOption{hostexec.WithEngineBinary(w.bin("podman"))}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = h.Close() })
	return h
}

// backend is a named way to build a Host in a world.
type backend struct {
	name string
	new  func(tb testing.TB, w *world) *hostexec.Host
}

// backends lists every backend the conformance tests run against.
func backends() []backend {
	return []backend{
		{"local", func(testing.TB, *world) *hostexec.Host { return hostexec.Local() }},
		{"ssh", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.ssh(tb)
		}},
		{"ssh-nomux", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.ssh(tb, hostexec.WithoutMultiplexing())
		}},
		{"docker", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.docker(tb)
		}},
		{"podman", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.podman(tb)
		}},
		{"docker-over-ssh", func(tb testing.TB, w *world) *hostexec.Host {
			tb.Helper()
			return w.docker(tb, hostexec.WithEngineHost(w.ssh(tb)))
		}},
	}
}

// --- fake programs, run in child processes ---

// fakeDir opens the directory of the running fake, where its switches
// and logs live.
func fakeDir() *os.Root {
	root, err := os.OpenRoot(filepath.Dir(os.Args[0]))
	if err != nil {
		panic(err)
	}
	return root
}

// record appends args as a JSON line to <dir>/<name>.log next to the
// running fake.
func record(name string, args []string) {
	data, _ := json.Marshal(args)
	f, err := fakeDir().OpenFile(name+".log", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
	_ = f.Close()
}

// switchOn reports whether the switch file name exists next to the fake.
func switchOn(name string) bool {
	_, err := fakeDir().Stat(name)
	return err == nil
}

// say writes a line to stdout, as the fake program's output.
func say(a ...any) { _, _ = fmt.Fprintln(os.Stdout, a...) }

// put writes s to stdout without a newline.
func put(s string) { _, _ = fmt.Fprint(os.Stdout, s) }

// sshValueFlags are the ssh options that take an argument.
const sshValueFlags = "BbcDEeFIiJLlmOoPpQRSWw"

// fakeSSH emulates the ssh client: it records its arguments, honors
// switch files that make it fail like ssh does, manages a fake control
// "socket", and runs the remote command with the local /bin/sh in a new
// session, as sshd does.
func fakeSSH() int {
	args := os.Args[1:]
	record("ssh", args)
	opts := map[string]string{}
	flags := map[string]bool{}
	var dest string
	var command []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			dest, command = args[i+1], args[i+2:]
			break
		}
		if len(a) != 2 || a[0] != '-' {
			dest, command = a, args[i+1:]
			break
		}
		if strings.IndexByte(sshValueFlags, a[1]) >= 0 {
			i++
			v := args[i]
			if a == "-o" {
				k, val, _ := strings.Cut(v, "=")
				if _, seen := opts[k]; !seen {
					opts[k] = val
				}
			} else {
				opts[a] = v
			}
			continue
		}
		flags[a] = true
	}
	_ = dest
	switch {
	case switchOn("auth-fail"):
		fmt.Fprintln(os.Stderr, "user@box: Permission denied (publickey).")
		return 255
	case switchOn("hostkey-fail"):
		fmt.Fprintln(os.Stderr, "Host key verification failed.")
		return 255
	case switchOn("unreachable"):
		fmt.Fprintln(os.Stderr, "ssh: connect to host box port 22: Connection refused")
		return 255
	}
	ctl := opts["ControlPath"]
	switch op := opts["-O"]; op {
	case "exit":
		record("ssh-events", []string{"exit"})
		if err := os.Remove(ctl); err != nil {
			fmt.Fprintln(os.Stderr, "Control socket connect: No such file or directory")
			return 255
		}
		return 0
	case "":
	default:
		return 255
	}
	if flags["-N"] {
		if opts["ControlMaster"] != "yes" || !flags["-f"] {
			return 2
		}
		if switchOn("master-fail") {
			fmt.Fprintln(os.Stderr, "master failed")
			return 255
		}
		record("ssh-events", []string{"master"})
		if err := os.WriteFile(ctl, nil, 0o600); err != nil {
			return 255
		}
		return 0
	}
	mode := "direct"
	if ctl != "" && ctl != "none" {
		if _, err := os.Stat(ctl); err == nil {
			mode = "mux"
		}
	}
	record("ssh-events", []string{mode})
	if path := opts["-W"]; path != "" {
		return stdioForward(path)
	}
	if switchOn("motd") {
		say("Welcome to box! (rc noise on stdout)")
		fmt.Fprintln(os.Stderr, "rc noise on stderr")
	}
	cmd := exec.Command("/bin/sh", "-c", strings.Join(command, " ")) //nolint:gosec,noctx // like ssh, the fake runs the command it is given
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return runChild(cmd, 255)
}

// runChild runs cmd and returns its exit code; death by signal gives
// sigCode, or 128+n when sigCode is 0.
func runChild(cmd *exec.Cmd, sigCode int) int {
	err := cmd.Run()
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			if sigCode != 0 {
				return sigCode
			}
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	fmt.Fprintln(os.Stderr, err)
	return 255
}

// stdioForward connects stdin and stdout to the Unix socket path, like
// ssh -W.
func stdioForward(path string) int {
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "unix", path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "channel 0: open failed: connect failed: %v\n", err)
		return 255
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 255
	}
	go func() {
		_, _ = io.Copy(uc, os.Stdin)
		_ = uc.CloseWrite()
	}()
	_, _ = io.Copy(os.Stdout, uc)
	return 0
}

// fakeEngine emulates the docker and podman clients: exec runs the
// command locally, run prints a container ID, rm forgets it.
func fakeEngine() int {
	name := filepath.Base(os.Args[0])
	args := os.Args[1:]
	record(name, args)
	i := 0
	for i < len(args) && args[i] != "exec" && args[i] != "run" && args[i] != "rm" {
		i++
	}
	if i == len(args) {
		return 125
	}
	sub, rest := args[i], args[i+1:]
	switch sub {
	case "run":
		if switchOn("run-fail") {
			fmt.Fprintln(os.Stderr, "Unable to find image")
			return 125
		}
		// Like the real engines, print the full ID even for a named
		// container.
		id := fakeContainerID
		_ = fakeDir().WriteFile("container-"+id, nil, 0o600)
		say(id)
		return 0
	case "rm":
		id := rest[len(rest)-1]
		if err := fakeDir().Remove("container-" + id); err != nil {
			fmt.Fprintln(os.Stderr, "Error response from daemon: No such container:", id)
			return 1
		}
		return 0
	}
	j := 0
	for j < len(rest) && strings.HasPrefix(rest[j], "-") {
		if rest[j] == "-u" || rest[j] == "-e" || rest[j] == "-w" {
			j++
		}
		j++
	}
	if j+1 >= len(rest) {
		return 125
	}
	if switchOn("exec-fail") {
		fmt.Fprintf(os.Stderr, "Error response from daemon: container %s is not running\n", rest[j])
		return 1
	}
	// With the "linger" switch, every exec after the first (the
	// commands that deliver signals to it) stays alive after its command
	// ends, until it is killed, like a slow client; its PID goes into a
	// file named linger-<pid>.
	linger := switchOn("linger") && len(loggedLines(name)) > 1
	cmd := exec.Command(rest[j+1], rest[j+2:]...) //nolint:gosec,noctx // like docker exec, the fake runs the command it is given
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	code := runChild(cmd, 0)
	if linger {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		_ = fakeDir().WriteFile("linger-"+strconv.Itoa(os.Getpid()), nil, 0o600)
		<-ch
	}
	return code
}

// fakeContainerID is the ID the fake engine gives every container it
// runs.
const fakeContainerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// loggedLines returns the lines the fake program name has recorded so
// far, as seen from a running fake.
func loggedLines(name string) []string {
	data, err := fakeDir().ReadFile(name + ".log")
	if err != nil {
		return nil
	}
	return slices.Collect(strings.Lines(string(data)))
}

// helper is the program the tests run on targets. Its first argument
// selects what it does.
func helper() int {
	args := os.Args[1:]
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "json":
		dir, _ := os.Getwd()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": args[1:], "env": os.Environ(), "dir": dir})
	case "args":
		for _, a := range args[1:] {
			put(a + "\x00")
		}
	case "env":
		for _, name := range args[1:] {
			v, ok := os.LookupEnv(name)
			if !ok {
				v = "<unset>"
			}
			put(name + "=" + v + "\x00")
		}
	case "pwd":
		dir, _ := os.Getwd()
		put(dir)
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "exit":
		put("out")
		_, _ = fmt.Fprint(os.Stderr, "err")
		code, _ := strconv.Atoi(args[1])
		return code
	case "signal":
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGTERM)
		say("ready")
		say(<-ch)
		return 3
	case "ignore":
		// Ignores signals; exits when stdin reaches EOF, so that a
		// remote copy never outlives its transport.
		signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		say("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "child":
		// A child that keeps stdout open after this process exits.
		c := exec.Command(os.Args[0], "hold") //nolint:gosec,noctx // the helper starts another copy of itself
		c.Stdout = os.Stdout
		if err := c.Start(); err != nil {
			return 1
		}
		say(c.Process.Pid)
	case "hold":
		// Waits for SIGTERM, which the test sends when done.
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		<-ch
	case "pgid":
		pgid, _ := syscall.Getpgid(0)
		say(os.Getpid(), pgid)
	default:
		return 2
	}
	return 0
}
