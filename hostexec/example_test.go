package hostexec_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// The zero [Host] is the local machine. Remote Hosts from [SSH], [Docker],
// [Podman] or [StartContainer] have the same methods, so this code runs
// unchanged on any of them. Values in [Cmd.Env] never appear on a command
// line, and a program that runs and fails returns an [*ExitError].
func Example() {
	ctx := context.Background()
	var h hostexec.Host

	cmd := h.Command("sh", "-c", `printf '%s, %s\n' "$GREETING" "$1"`, "sh", "world")
	cmd.Env = []string{"GREETING=hello"} // never on a command line
	out, err := cmd.Output(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))

	err = h.Command("sh", "-c", "exit 3").Run(ctx)
	if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
		fmt.Println("exit code", ee.Code)
	}
	// Output:
	// hello, world
	// exit code 3
}

// Host options apply to every program the Host runs: [WithEnv] adds
// variables, [WithUnset] removes inherited ones and [WithDir] sets the
// default working directory. A [Cmd.Env] entry wins over a [WithEnv]
// entry with the same name.
func ExampleLocal() {
	ctx := context.Background()
	h := hostexec.Local(
		hostexec.WithEnv("APP_ENV=staging", "LOG_LEVEL=info"),
		hostexec.WithUnset("HOME"),
		hostexec.WithDir("/"),
	)

	cmd := h.Command("sh", "-c", `echo "$APP_ENV $LOG_LEVEL ${HOME-unset} $(pwd)"`)
	cmd.Env = []string{"LOG_LEVEL=debug"}
	out, err := cmd.Output(ctx)
	fmt.Print(string(out))
	fmt.Println(err)
	// Output:
	// staging debug unset /
	// <nil>
}

// WithParentDeathSignal makes the kernel signal local programs when the
// parent process dies. It works on Linux and is a no-op elsewhere, so the
// same code runs everywhere; programs run normally either way.
func ExampleWithParentDeathSignal() {
	h := hostexec.Local(hostexec.WithParentDeathSignal(syscall.SIGKILL))
	out, err := h.Command("echo", "started").Output(context.Background())
	fmt.Print(string(out))
	fmt.Println(err)
	// Output:
	// started
	// <nil>
}

// SSH drives the system ssh client, so the user's ssh configuration, keys
// and agent apply. [Host.Connect] is optional; it surfaces authentication
// and host-key failures before the first command. The example needs a
// server, so it is compiled but not run.
//
//nolint:testableexamples // needs an SSH server
func ExampleSSH() {
	ctx := context.Background()
	h, err := hostexec.SSH("deploy@build.example.com",
		hostexec.WithPort(2222),
		hostexec.WithHostKeyPolicy(hostexec.HostKeyAcceptNew), // default: HostKeyStrict
		hostexec.WithConnectTimeout(5*time.Second),
		hostexec.WithEnv("LANG=C.UTF-8"),
	)
	if err != nil {
		fmt.Println(err) // a malformed destination or option: fs.ErrInvalid
		return
	}
	defer func() { _ = h.Close() }() // stops the shared connection

	if err := h.Connect(ctx); err != nil {
		switch {
		case errors.Is(err, hostexec.ErrAuth):
			fmt.Println("no usable key for the server:", err)
		case errors.Is(err, hostexec.ErrHostKey):
			fmt.Println("unknown or changed host key:", err)
		default:
			fmt.Println(err) // a *hostexec.TransportError with ssh's stderr
		}
		return
	}

	out, err := h.Command("uname", "-sr").Output(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
}

// Docker enters a running container with docker exec. [WithEngineHost]
// runs the docker client on another Host, here a server reached over SSH.
// The example needs Docker, so it is compiled but not run.
//
//nolint:testableexamples // needs Docker and an SSH server
func ExampleDocker() {
	ctx := context.Background()

	web, err := hostexec.Docker("web", hostexec.WithUser("app"), hostexec.WithDir("/srv/app"))
	if err != nil {
		fmt.Println(err)
		return
	}
	out, err := web.Command("ls").Output(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))

	server, err := hostexec.SSH("deploy@build.example.com")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = server.Close() }()
	remote, err := hostexec.Docker("web", hostexec.WithEngineHost(server))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(remote) // docker:web@ssh:deploy@build.example.com
}

// StartContainer starts a throwaway container that [Host.Close] removes,
// a sandbox for running untrusted programs: no network, the source mounted
// read-only, a memory limit. The example needs Podman, so it is compiled
// but not run.
//
//nolint:testableexamples // needs Podman
func ExampleStartContainer() {
	ctx := context.Background()
	box, err := hostexec.StartContainer(ctx, hostexec.EnginePodman, "docker.io/library/alpine:3",
		hostexec.WithNetwork("none"),
		hostexec.WithVolume("/srv/checkout:/src:ro"),
		hostexec.WithRunArgs("--memory", "512m"),
		hostexec.WithDir("/src"),
	)
	if err != nil {
		fmt.Println(err) // the engine's error, an *ExitError with its stderr
		return
	}
	defer func() { _ = box.Close() }() // podman rm -f

	if err := box.WriteFile(ctx, "/tmp/input.txt", []byte("data\n"), 0o644); err != nil {
		fmt.Println(err)
		return
	}
	out, err := box.Command("wc", "-l", "/tmp/input.txt").Output(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
}

// Output collects standard output. When the program fails, the end of its
// standard error is in [ExitError.Stderr], and the output written before
// the failure is still returned.
func ExampleCmd_Output() {
	ctx := context.Background()
	var h hostexec.Host

	out, err := h.Command("sh", "-c", `echo partial; echo "disk full" >&2; exit 2`).Output(ctx)
	fmt.Printf("%q\n", out)
	if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
		fmt.Printf("code %d, stderr %q\n", ee.Code, ee.Stderr)
	}
	// Output:
	// "partial\n"
	// code 2, stderr "disk full\n"
}

// StdinPipe and StdoutPipe stream to and from a long-running program;
// [Cmd.Signal] reaches its whole process group.
func ExampleCmd_StdoutPipe() {
	ctx := context.Background()
	var h hostexec.Host

	cmd := h.Command("sh", "-c", `trap 'echo stopping; exit 0' TERM; echo ready; while :; do sleep 1; done`)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := cmd.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	r := bufio.NewReader(stdout)
	line, _ := r.ReadString('\n')
	fmt.Print(line)

	if err := cmd.Signal(ctx, syscall.SIGTERM); err != nil {
		fmt.Println(err)
	}
	line, _ = r.ReadString('\n')
	fmt.Print(line)
	fmt.Println(cmd.Wait())
	// Output:
	// ready
	// stopping
	// <nil>
}

// The context passed to Start bounds the program's life. When it is
// canceled, [Cmd.CancelSignal] goes to the program's process group, giving
// it [Cmd.WaitDelay] to clean up before it is killed. Wait then returns an
// error that wraps the context's error, even though the program exited 0.
func ExampleCmd_Start_cancel() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var h hostexec.Host

	cmd := h.Command("sh", "-c", `trap 'echo cleaning up; exit 0' TERM; echo working; while :; do sleep 1; done`)
	cmd.CancelSignal = syscall.SIGTERM // the default is SIGKILL
	cmd.WaitDelay = 5 * time.Second    // SIGKILL if still running after this
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := cmd.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	r := bufio.NewReader(stdout)
	line, _ := r.ReadString('\n')
	fmt.Print(line)

	cancel()
	line, _ = r.ReadString('\n')
	fmt.Print(line)

	err = cmd.Wait()
	_, isExit := errors.AsType[*hostexec.ExitError](err)
	fmt.Println(errors.Is(err, context.Canceled), isExit)
	// Output:
	// working
	// cleaning up
	// true false
}

// A program killed by a signal reports 128 plus the signal's number as its
// code, as a shell does. Only the local backend also knows the signal's
// name.
func ExampleExitError() {
	ctx := context.Background()
	var h hostexec.Host

	err := h.Command("sh", "-c", "kill -KILL $$").Run(ctx)
	if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
		fmt.Println(ee.Code, ee.Signal)
		fmt.Println(ee)
	}
	// Output:
	// 137 KILL
	// hostexec: exit status 137 (signal KILL)
}

// WriteFile replaces a file atomically with exactly the mode given: the
// umask does not apply. File operations take absolute paths and report
// missing files with [fs.ErrNotExist].
func ExampleHost_WriteFile() {
	ctx := context.Background()
	h := hostexec.Local()

	dir, err := h.MkdirTemp(ctx, "", "example-")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = h.RemoveAll(ctx, dir) }()

	name := filepath.Join(dir, "app.conf")
	if err := h.WriteFile(ctx, name, []byte("level=debug\n"), 0o664); err != nil {
		fmt.Println(err)
		return
	}
	fi, err := os.Stat(name)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(fi.Mode())

	_, err = h.ReadFile(ctx, filepath.Join(dir, "missing.conf"))
	fmt.Println(errors.Is(err, fs.ErrNotExist))
	_, err = h.ReadFile(ctx, "app.conf")
	fmt.Println(errors.Is(err, fs.ErrInvalid)) // relative path
	// Output:
	// -rw-rw-r--
	// true
	// true
}

// WriteFS copies a generated tree into a new directory atomically, keeping
// each file's mode.
func ExampleHost_WriteFS() {
	ctx := context.Background()
	h := hostexec.Local()

	tmp, err := h.MkdirTemp(ctx, "", "example-")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = h.RemoveAll(ctx, tmp) }()

	dir := filepath.Join(tmp, "config")
	err = h.WriteFS(ctx, dir, fstest.MapFS{
		"settings.json":     {Data: []byte(`{"theme":"dark"}`), Mode: 0o644},
		".credentials.json": {Data: []byte(`{"token":"..."}`), Mode: 0o600},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	data, err := h.ReadFile(ctx, filepath.Join(dir, "settings.json"))
	fmt.Println(string(data), err)

	// The directory exists now, so a second copy is refused.
	err = h.WriteFS(ctx, dir, fstest.MapFS{})
	fmt.Println(errors.Is(err, fs.ErrExist))
	// Output:
	// {"theme":"dark"} <nil>
	// true
}

// LookPath searches the target's PATH as the Host's programs see it. A
// missing program wraps [ErrNotFound], both from LookPath and from
// starting it.
func ExampleHost_LookPath() {
	ctx := context.Background()
	var h hostexec.Host

	p, err := h.LookPath(ctx, "sh")
	fmt.Println(filepath.Base(p), filepath.IsAbs(p), err)

	_, err = h.LookPath(ctx, "hostexec-no-such-program")
	fmt.Println(errors.Is(err, hostexec.ErrNotFound))
	err = h.Command("hostexec-no-such-program").Run(ctx)
	fmt.Println(errors.Is(err, hostexec.ErrNotFound))
	// Output:
	// sh true <nil>
	// true
	// true
}

// DialCommand turns a program's stdin and stdout into a net.Conn, for
// protocols spoken over a stdio bridge.
func ExampleHost_DialCommand() {
	ctx := context.Background()
	var h hostexec.Host

	conn, err := h.DialCommand(ctx, "cat") // echoes what it reads
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = conn.Close() }()

	if _, err := fmt.Fprintln(conn, `{"jsonrpc":"2.0","method":"ping"}`); err != nil {
		fmt.Println(err)
		return
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	fmt.Print(line)
	fmt.Println(err)
	// Output:
	// {"jsonrpc":"2.0","method":"ping"}
	// <nil>
}

// DialUnix connects to a Unix socket on the target: directly on the local
// machine, through ssh -W over SSH. Here a local echo server listens on
// the socket.
func ExampleHost_DialUnix() {
	ctx := context.Background()
	h := hostexec.Local()

	dir, err := h.MkdirTemp(ctx, "", "sock-")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = h.RemoveAll(ctx, dir) }()

	sock := filepath.Join(dir, "echo.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", sock)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = io.Copy(c, c)
	}()

	conn, err := h.DialUnix(ctx, sock)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintln(conn, "hello"); err != nil {
		fmt.Println(err)
		return
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	fmt.Print(line)
	fmt.Println(err)
	// Output:
	// hello
	// <nil>
}

// Via returns the shell command line that reaches a target, for tools that
// take one; append a shell line, quoted as one word, to run it there.
// Constructors do not connect, so this runs without a server or engine.
func ExampleHost_Via() {
	server, err := hostexec.SSH("deploy@build.example.com", hostexec.WithPort(2222))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = server.Close() }()
	via, err := server.Via()
	fmt.Println(server)
	fmt.Println(via, err)

	web, err := hostexec.Docker("web", hostexec.WithUser("app"))
	if err != nil {
		fmt.Println(err)
		return
	}
	via, err = web.Via()
	fmt.Println(web)
	fmt.Println(via, err)

	// The engine runs on another Host: there is no single command line.
	remote, err := hostexec.Docker("web", hostexec.WithEngineHost(server))
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = remote.Via()
	fmt.Println(remote)
	fmt.Println(errors.Is(err, errors.ErrUnsupported))
	// Output:
	// ssh:deploy@build.example.com
	// ssh -T -e none -x -a -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 -o ClearAllForwardings=yes -o LogLevel=ERROR -p 2222 -- deploy@build.example.com <nil>
	// docker:web
	// docker exec -i -u app web /bin/sh -c <nil>
	// docker:web@ssh:deploy@build.example.com
	// true
}
