package hostexec_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/hostexec"
)

// The zero Host is the local machine. Remote Hosts from SSH, Docker,
// Podman or StartContainer have the same methods.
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
	defer h.RemoveAll(ctx, tmp) //nolint:errcheck // best-effort cleanup in an example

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

// StdinPipe and StdoutPipe stream to and from a long-running program; Signal
// reaches its whole process group.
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
