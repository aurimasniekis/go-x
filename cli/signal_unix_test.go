//go:build unix

package cli_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/aurimasniekis/go-x/cli"
)

const helperEnv = "CLI_TEST_HELPER"

// TestHelperProcess is the body of the child process the signal tests
// start; it does nothing in a normal test run.
func TestHelperProcess(t *testing.T) { //nolint:paralleltest // helper process body, runs as the child only
	mode := os.Getenv(helperEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	// Stand-in for work that ends when stdin closes.
	waitStdin := func() { _, _ = io.Copy(io.Discard, os.Stdin) }
	switch mode {
	case "default":
		cli.Main(func(ctx context.Context, _ []string, stdout, _ io.Writer) error {
			_, _ = fmt.Fprintln(stdout, "ready")
			<-ctx.Done()
			return ctx.Err()
		}, cli.WithName("app"))
	case "nosignals":
		cli.Main(func(_ context.Context, _ []string, stdout, _ io.Writer) error {
			_, _ = fmt.Fprintln(stdout, "ready")
			waitStdin()
			return nil
		}, cli.WithSignals())
	case "hang":
		cli.Main(func(ctx context.Context, _ []string, stdout, _ io.Writer) error {
			_, _ = fmt.Fprintln(stdout, "ready")
			<-ctx.Done()
			_, _ = fmt.Fprintln(stdout, "canceled")
			waitStdin() // shutdown that never finishes
			return nil
		})
	}
	os.Exit(99) //nolint:revive // Main never returns; exit loudly if it does
}

type child struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines *bufio.Scanner
}

func startChild(t *testing.T, mode string) *child {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperProcess$") //nolint:gosec // re-executes this test binary
	cmd.Env = append(os.Environ(), helperEnv+"="+mode)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	c := &child{cmd: cmd, stdin: stdin, lines: bufio.NewScanner(out)}
	c.expect(t, "ready")
	return c
}

func (c *child) expect(t *testing.T, want string) {
	t.Helper()
	if !c.lines.Scan() || c.lines.Text() != want {
		t.Fatalf("child output = %q (err %v), want %q", c.lines.Text(), c.lines.Err(), want)
	}
}

func (c *child) wait(t *testing.T) *os.ProcessState {
	t.Helper()
	_ = c.stdin.Close()
	err := c.cmd.Wait()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return c.cmd.ProcessState
}

func TestMainSignals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mode string
		sig  syscall.Signal
		want int
	}{
		{"SIGINT exits 130", "default", syscall.SIGINT, 130},
		{"SIGTERM exits 143", "default", syscall.SIGTERM, 143},
		{"no signals ignores SIGCHLD", "nosignals", syscall.SIGCHLD, 0},
		{"no signals ignores SIGWINCH", "nosignals", syscall.SIGWINCH, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := startChild(t, tt.mode)
			if err := c.cmd.Process.Signal(tt.sig); err != nil {
				t.Fatal(err)
			}
			if got := c.wait(t).ExitCode(); got != tt.want {
				t.Errorf("exit code = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestMainSecondSignalKills(t *testing.T) {
	t.Parallel()
	c := startChild(t, "hang")
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	c.expect(t, "canceled") // first signal handled, shutdown now hangs
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ws, ok := c.wait(t).Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("wait status = %+v, want killed by SIGTERM", c.cmd.ProcessState)
	}
}
