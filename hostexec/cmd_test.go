package hostexec_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

func TestCmdMisuse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var h hostexec.Host

	var zero hostexec.Cmd
	if err := zero.Start(ctx); err == nil {
		t.Error("zero Cmd started")
	}

	cmd := h.Command("true")
	if err := cmd.Wait(); err == nil {
		t.Error("Wait before Start succeeded")
	}
	if err := cmd.Signal(ctx, os.Interrupt); err == nil {
		t.Error("Signal before Start succeeded")
	}
	if err := cmd.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(ctx); err == nil {
		t.Error("second Start succeeded")
	}
	if err := cmd.Wait(); err == nil {
		t.Error("second Wait succeeded")
	}
	if _, err := cmd.StdinPipe(); err == nil {
		t.Error("StdinPipe after Start succeeded")
	}
	if _, err := cmd.StdoutPipe(); err == nil {
		t.Error("StdoutPipe after Start succeeded")
	}
	if _, err := cmd.StderrPipe(); err == nil {
		t.Error("StderrPipe after Start succeeded")
	}

	cmd = h.Command("true")
	if _, err := cmd.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.StdoutPipe(); err == nil {
		t.Error("second StdoutPipe succeeded")
	}
	if _, err := cmd.Output(ctx); err == nil {
		t.Error("Output with a stdout pipe succeeded")
	}

	cmd = h.Command("true")
	cmd.Stdin = strings.NewReader("")
	if _, err := cmd.StdinPipe(); err == nil {
		t.Error("StdinPipe with Stdin set succeeded")
	}
	cmd = h.Command("true")
	cmd.Stderr = os.Stderr
	if _, err := cmd.StderrPipe(); err == nil {
		t.Error("StderrPipe with Stderr set succeeded")
	}
	if _, err := cmd.CombinedOutput(ctx); err == nil {
		t.Error("CombinedOutput with Stderr set succeeded")
	}
	cmd = h.Command("true")
	cmd.Stdout = os.Stdout
	if _, err := cmd.CombinedOutput(ctx); err == nil {
		t.Error("CombinedOutput with Stdout set succeeded")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := h.Command("true").Run(canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("Run with a canceled context: %v", err)
	}
}

func TestCmdString(t *testing.T) {
	t.Parallel()
	cmd := hostexec.Local().Command("echo", "a b", "-n", "it's")
	cmd.Env = []string{"SECRET=x"}
	if got, want := cmd.String(), `echo 'a b' -n 'it'\''s'`; got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
}

func TestLocalOptions(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := hostexec.Local(
		hostexec.WithEnv("HX_BASE=base-secret-value"),
		hostexec.WithUnset("HX_INHERITED"),
		hostexec.WithDir(w.dir),
		hostexec.WithLogger(logger),
		nil,
	)
	out, err := h.Command(w.helper, "env", "HX_BASE", "HX_INHERITED").Output(t.Context())
	if err != nil || string(out) != "HX_BASE=base-secret-value\x00HX_INHERITED=<unset>\x00" {
		t.Errorf("env %q, %v", out, err)
	}
	if out, err := h.Command(w.helper, "pwd").Output(t.Context()); err != nil || string(out) != w.dir {
		t.Errorf("dir %q, %v", out, err)
	}
	if !strings.Contains(logs.String(), "HX_BASE") || strings.Contains(logs.String(), "base-secret-value") {
		t.Errorf("logs must name variables without values:\n%s", logs.String())
	}
	if p, err := h.LookPath(t.Context(), "sh"); err != nil || !strings.HasSuffix(p, "/sh") {
		t.Errorf("LookPath = %q, %v", p, err)
	}
	if h.String() != "local" || h.Connect(t.Context()) != nil {
		t.Error("local String or Connect")
	}
}

// TestWaitDelayOutput checks that a child holding stdout open does not
// keep Wait waiting beyond WaitDelay.
func TestLocalParentDeathSignalRuns(t *testing.T) {
	t.Parallel()
	h := hostexec.Local(hostexec.WithParentDeathSignal(syscall.SIGTERM))
	out, err := h.Command("echo", "ok").Output(t.Context())
	if err != nil || string(out) != "ok\n" {
		t.Errorf("output %q, %v", out, err)
	}
}

func TestWaitDelayOutput(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	cmd := hostexec.Local().Command(w.helper, "child")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.WaitDelay = 20 * time.Millisecond
	if err := cmd.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatalf("child pid %q: %v", out.String(), err)
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
}

// TestSignalGroup checks that local signals reach the program's children.
func TestSignalGroup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	cmd := hostexec.Local().Command("/bin/sh", "-c", `"$0" signal & wait`, w.helper)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("ready\n"))
	if _, err := stdout.Read(buf); err != nil || string(buf) != "ready\n" {
		t.Fatalf("read %q, %v", buf, err)
	}
	if err := cmd.Signal(t.Context(), syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	rest := make([]byte, 64)
	n, _ := stdout.Read(rest)
	if !strings.Contains(string(rest[:n]), "user defined signal 2") {
		t.Errorf("child got %q", rest[:n])
	}
	ee, ok := errors.AsType[*hostexec.ExitError](cmd.Wait())
	if !ok || ee.Code != 128+int(syscall.SIGUSR2) || ee.Signal != "USR2" || !strings.Contains(ee.Error(), "USR2") {
		t.Errorf("Wait = %v", ee)
	}
}

func TestLocalFileErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var h hostexec.Host
	dir := t.TempDir()
	if _, err := h.RealPath(ctx, dir+"/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("RealPath: %v", err)
	}
	if err := h.WriteFS(ctx, dir+"/x", os.DirFS(dir+"/missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("WriteFS from a missing fs: %v", err)
	}
	if _, err := h.LookPath(ctx, dir); !errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("LookPath(dir): %v", err)
	}
}
