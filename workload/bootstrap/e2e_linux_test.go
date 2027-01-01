//go:build linux

package bootstrap_test

// These tests run the built binary as a workload would be started.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

// configured returns a configuration directory with c.
func configured(t *testing.T, c bootstrap.Config) string {
	t.Helper()
	content, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return withDocument(t, content)
}

func withDocument(t *testing.T, content []byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, bootstrap.ConfigFile), content, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// wrapped is the command line of the bootstrap before command.
func wrapped(t *testing.T, dir string, command ...string) []string {
	t.Helper()
	return append([]string{hostBinary(t), "exec", "--config", dir, "--"}, command...)
}

// command is argv as a process of the test. It is killed if it hangs, so that
// the test fails and says where.
func command(t *testing.T, argv []string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute*2)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: the tests' own command lines
	cmd.WaitDelay = 10 * time.Second                      // a child of the command may hold its output open
	return cmd
}

// run starts argv and returns its output and how it ended.
func run(t *testing.T, env []string, argv ...string) (stdout, stderr string, state *os.ProcessState) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := command(t, argv)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, &out, &errOut
	err := cmd.Run()
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), cmd.ProcessState
}

func output(t *testing.T, env []string, argv ...string) string {
	t.Helper()
	out, errOut, state := run(t, env, argv...)
	if !state.Success() {
		t.Fatalf("%q: %s: %s", argv, state, errOut)
	}
	return out
}

func testEnv() []string {
	return []string{
		"PATH=/usr/bin:/bin", "EMPTY=", "SPACES= a  b ", "EQUALS=a=b=c", "LINES=one\ntwo",
		"QUOTES=\"'$(x)'\"", "lower.dotted-name=1",
	}
}

func TestExecKeepsArguments(t *testing.T) {
	t.Parallel()
	dir := configured(t, bootstrap.Config{})
	args := []string{"", "a b", "  ", "--config", "--", "-n", "line\nbreak", "$HOME", "*", `"q"`, "ü"}
	want := strings.Join(args, "\x00") + "\x00"
	got := output(t, testEnv(), wrapped(t, dir, append([]string{"/usr/bin/printf", `%s\000`}, args...)...)...)
	if got != want {
		t.Errorf("arguments = %q, want %q", got, want)
	}
}

func TestExecKeepsEnvironment(t *testing.T) {
	t.Parallel()
	direct := output(t, testEnv(), "/bin/cat", "/proc/self/environ")

	t.Run("nothing configured", func(t *testing.T) {
		t.Parallel()
		got := output(t, testEnv(), wrapped(t, configured(t, bootstrap.Config{}), "/bin/cat", "/proc/self/environ")...)
		if got != direct {
			t.Errorf("environment = %q, want %q", got, direct)
		}
	})
	t.Run("configured", func(t *testing.T) {
		t.Parallel()
		dir := configured(t, bootstrap.Config{
			Env:   map[string]string{"ADDED": "yes", "EMPTY": "not used", "SPACES": "not used"},
			Force: map[string]string{"EQUALS": "forced"},
		})
		got := output(t, testEnv(), wrapped(t, dir, "/bin/cat", "/proc/self/environ")...)
		want := strings.Replace(direct, "EQUALS=a=b=c\x00", "EQUALS=forced\x00", 1) + "ADDED=yes\x00"
		if got != want {
			t.Errorf("environment = %q, want %q", got, want)
		}
	})
}

// Without the bootstrap a program has less, never more.
func TestWithoutBootstrapNothingIsAdded(t *testing.T) {
	t.Parallel()
	dir := configured(t, bootstrap.Config{Env: map[string]string{"ADDED": "yes"}})
	with := output(t, testEnv(), wrapped(t, dir, "/bin/cat", "/proc/self/environ")...)
	without := output(t, testEnv(), "/bin/cat", "/proc/self/environ")
	if !strings.Contains(with, "ADDED=yes") || strings.Contains(without, "ADDED=yes") {
		t.Errorf("with = %q, without = %q", with, without)
	}
}

// statusLines returns the lines of /proc/self/status that begin with a name.
func statusLines(t *testing.T, status string, names ...string) []string {
	t.Helper()
	var lines []string
	for line := range strings.Lines(status) {
		name, _, _ := strings.Cut(line, ":")
		if slices.Contains(names, name) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) != len(names) {
		t.Fatalf("status lacks one of %v: %q", names, status)
	}
	return lines
}

func TestExecKeepsUserAndProcess(t *testing.T) {
	t.Parallel()
	dir := configured(t, bootstrap.Config{})
	names := []string{"Uid", "Gid", "Groups", "CapEff", "CapBnd", "NoNewPrivs", "Umask"}
	direct := statusLines(t, output(t, testEnv(), "/bin/cat", "/proc/self/status"), names...)
	got := statusLines(t, output(t, testEnv(), wrapped(t, dir, "/bin/cat", "/proc/self/status")...), names...)
	if !slices.Equal(got, direct) {
		t.Errorf("status = %q, want %q", got, direct)
	}

	// The same process, in the same directory, with the same limits and files.
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Close() }()
	_, err = write.WriteString("fd3")
	if err := errors.Join(err, write.Close()); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	argv := wrapped(t, dir, "/bin/sh", "-c", "echo $$; pwd -P; ulimit -n; ulimit -Hn; cat <&3; echo; cat")
	cmd := command(t, argv)
	var out bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Stdout = testEnv(), work, &out
	cmd.Stdin, cmd.ExtraFiles = strings.NewReader("stdin"), []*os.File{read}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	limits := output(t, testEnv(), "/bin/sh", "-c", "ulimit -n; ulimit -Hn")
	resolved, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Itoa(cmd.Process.Pid) + "\n" + resolved + "\n" + limits + "fd3\nstdin"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

func TestExecKeepsExitCodes(t *testing.T) {
	t.Parallel()
	dir := configured(t, bootstrap.Config{})
	for _, code := range []int{0, 1, 2, 42, 125, 126, 127, 255} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()
			_, errOut, state := run(t, testEnv(), wrapped(t, dir, "sh", "-c", "exit "+strconv.Itoa(code))...)
			if state.ExitCode() != code || errOut != "" {
				t.Errorf("exit = %d, want %d: %q", state.ExitCode(), code, errOut)
			}
		})
	}
}

func TestExecFailureCodes(t *testing.T) {
	t.Parallel()
	files := t.TempDir()
	plain := filepath.Join(files, "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := configured(t, bootstrap.Config{})
	with := func(argv ...string) []string { return append([]string{hostBinary(t)}, argv...) }
	tests := map[string]struct {
		argv []string
		code int
	}{
		"not in PATH":        {wrapped(t, good, "no-such-command"), bootstrap.ExitNotFound},
		"no such path":       {wrapped(t, good, "/no/such/command"), bootstrap.ExitNotFound},
		"empty command":      {wrapped(t, good, ""), bootstrap.ExitNotFound},
		"not executable":     {wrapped(t, good, plain), bootstrap.ExitCannotExec},
		"a directory":        {wrapped(t, good, files), bootstrap.ExitCannotExec},
		"not a program":      {wrapped(t, good, "/dev/null"), bootstrap.ExitCannotExec},
		"no command":         {with("exec", "--config", good, "--"), bootstrap.ExitError},
		"no arguments":       {with(), bootstrap.ExitError},
		"unknown flag":       {with("exec", "--other", "true"), bootstrap.ExitError},
		"no configuration":   {wrapped(t, t.TempDir(), "true"), bootstrap.ExitError},
		"unknown protocol":   {wrapped(t, withDocument(t, []byte(`{"protocol":2}`)), "true"), bootstrap.ExitError},
		"broken document":    {wrapped(t, withDocument(t, []byte(`{`)), "true"), bootstrap.ExitError},
		"relay without file": {with("relay", "--config", t.TempDir()), bootstrap.ExitError},
		"probe without JSON": {with("probe"), bootstrap.ExitError},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, errOut, state := run(t, testEnv(), tt.argv...)
			if state.ExitCode() != tt.code || out != "" || !strings.HasPrefix(errOut, "bootstrap: ") {
				t.Errorf("exit = %d, want %d; output %q; errors %q", state.ExitCode(), tt.code, out, errOut)
			}
		})
	}
}

// start runs argv and returns once it has printed a line.
func start(t *testing.T, argv []string, fromStderr bool) *exec.Cmd {
	t.Helper()
	cmd := command(t, argv)
	cmd.Env = testEnv()
	var pipe io.ReadCloser
	var err error
	if fromStderr {
		pipe, err = cmd.StderrPipe()
	} else {
		pipe, err = cmd.StdoutPipe()
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(pipe).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// catchIgnored makes processes of this test start with SIGHUP and SIGINT at
// their defaults, also when the test itself was started with them ignored, as
// by nohup: a shell cannot trap a signal that was ignored when it started.
func catchIgnored(t *testing.T) {
	t.Helper()
	for _, s := range []os.Signal{syscall.SIGHUP, syscall.SIGINT} {
		if signal.Ignored(s) {
			caught := make(chan os.Signal, 1)
			signal.Notify(caught, s)
			t.Cleanup(func() { signal.Stop(caught) })
		}
	}
}

// A signal sent to the process reaches the command.
func TestExecPassesSignals(t *testing.T) {
	t.Parallel()
	catchIgnored(t)
	dir := configured(t, bootstrap.Config{})
	signals := map[string]syscall.Signal{
		"TERM": syscall.SIGTERM, "INT": syscall.SIGINT, "HUP": syscall.SIGHUP,
		"QUIT": syscall.SIGQUIT, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2,
	}
	for name, sig := range signals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := "trap 'kill $!; exit 42' " + name + "; sleep 60 >/dev/null & echo ready; wait"
			cmd := start(t, wrapped(t, dir, "sh", "-c", script), false)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if cmd.ProcessState.ExitCode() != 42 {
				t.Errorf("state = %s", cmd.ProcessState)
			}
		})
	}
	t.Run("killed by a signal", func(t *testing.T) {
		t.Parallel()
		cmd := start(t, wrapped(t, dir, "sh", "-c", "echo ready; exec sleep 60 >/dev/null"), false)
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
			t.Errorf("state = %s", cmd.ProcessState)
		}
	})
}

// ignored returns the ignored signals of a command that a shell starts with
// trap "" for names.
func ignored(t *testing.T, names string, argv []string) uint64 {
	t.Helper()
	script := `trap "" ` + names + `; exec "$@"`
	status := output(t, testEnv(), append([]string{"/bin/sh", "-c", script, "sh"}, argv...)...)
	_, mask, _ := strings.Cut(statusLines(t, status, "SigIgn")[0], ":")
	bits, err := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	return bits
}

// Which ignored signals stay ignored is decided by the Go runtime. This test
// shows what the documentation says about it.
func TestExecAndIgnoredSignals(t *testing.T) {
	t.Parallel()
	dir := configured(t, bootstrap.Config{})
	bit := func(s syscall.Signal) uint64 { return 1 << (uint(s) - 1) }
	command := []string{"/bin/cat", "/proc/self/status"}
	const names = "HUP INT CONT TSTP TTIN TTOU QUIT TERM USR1"
	kept := bit(syscall.SIGHUP) | bit(syscall.SIGINT) | bit(syscall.SIGCONT) |
		bit(syscall.SIGTSTP) | bit(syscall.SIGTTIN) | bit(syscall.SIGTTOU)
	reset := bit(syscall.SIGQUIT) | bit(syscall.SIGTERM) | bit(syscall.SIGUSR1)

	direct := ignored(t, names, command)
	if direct&(kept|reset) != kept|reset {
		t.Skipf("the shell cannot ignore these signals here: %x", direct)
	}
	got := ignored(t, names, wrapped(t, dir, command...))
	if got&kept != kept {
		t.Errorf("ignored = %x, want %x kept", got, kept)
	}
	if got&reset != 0 {
		t.Errorf("ignored = %x: the documentation says %x is reset", got, reset)
	}
}

// blocked returns the blocked signals of a command that env starts with names
// blocked.
func blocked(t *testing.T, names string, argv []string) uint64 {
	t.Helper()
	status := output(t, testEnv(), append([]string{"/usr/bin/env", "--block-signal=" + names}, argv...)...)
	_, mask, _ := strings.Cut(statusLines(t, status, "SigBlk")[0], ":")
	bits, err := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	return bits
}

// The Go runtime also unblocks some of the signals that the starter blocked.
// This test shows what the documentation says about it.
func TestExecAndBlockedSignals(t *testing.T) {
	t.Parallel()
	if _, _, state := run(t, testEnv(), "/usr/bin/env", "--block-signal=USR1", "true"); !state.Success() {
		t.Skip("env cannot block signals")
	}
	dir := configured(t, bootstrap.Config{})
	bit := func(s syscall.Signal) uint64 { return 1 << (uint(s) - 1) }
	command := []string{"/bin/cat", "/proc/self/status"}
	const names = "HUP,INT,QUIT,TERM,USR1,USR2,ALRM,PIPE"
	kept := bit(syscall.SIGUSR1) | bit(syscall.SIGUSR2) | bit(syscall.SIGALRM) | bit(syscall.SIGPIPE)
	unblocked := bit(syscall.SIGHUP) | bit(syscall.SIGINT) | bit(syscall.SIGQUIT) | bit(syscall.SIGTERM)

	direct := blocked(t, names, command)
	if direct&(kept|unblocked) != kept|unblocked {
		t.Skipf("the signals cannot be blocked here: %x", direct)
	}
	got := blocked(t, names, wrapped(t, dir, command...))
	if got&kept != kept {
		t.Errorf("blocked = %x, want %x kept", got, kept)
	}
	if got&unblocked != 0 {
		t.Errorf("blocked = %x: the documentation says %x is unblocked", got, unblocked)
	}
}

// The Go runtime ends the binary with 2 when it cannot start, before the
// command: the one code that is not the bootstrap's and not the command's.
func TestExecExitCodeOfTheRuntime(t *testing.T) {
	t.Parallel()
	argv := wrapped(t, configured(t, bootstrap.Config{}), "/bin/echo", "ran")
	out, errOut, state := run(t, append(testEnv(), "GOMEMLIMIT=bad"), argv...)
	if state.ExitCode() != 2 || out != "" {
		t.Errorf("exit = %d, output %q: %s", state.ExitCode(), out, errOut)
	}
}

func TestHoldStopsOnSignal(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			cmd := start(t, []string{hostBinary(t), "hold"}, true)
			if err := cmd.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestVersionRole(t *testing.T) {
	t.Parallel()
	out := output(t, nil, hostBinary(t), "version")
	if !strings.Contains(out, `"protocol":1`) || !strings.Contains(out, `"os":"linux"`) {
		t.Errorf("version = %q", out)
	}
}
