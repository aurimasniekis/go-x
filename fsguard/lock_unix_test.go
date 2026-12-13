//go:build unix

package fsguard_test

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/fsguard"
)

// startHolder runs this test binary as a child that holds the lock on path.
// It returns the child's PID and a function that stops it and waits.
func startHolder(t *testing.T, path string) (pid int, stop func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // our own test binary
	cmd.Env = append(os.Environ(), helperEnv+"="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("helper: %v", err)
	}
	f := strings.Fields(line)
	if len(f) != 2 || f[0] != "ready" {
		t.Fatalf("helper said %q", line)
	}
	pid, err = strconv.Atoi(f[1])
	if err != nil {
		t.Fatal(err)
	}
	var stopped bool
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		_ = in.Close()
		_ = cmd.Wait()
	}
	t.Cleanup(stop)
	return pid, stop
}

func TestLockContentionAcrossProcesses(t *testing.T) {
	t.Parallel()
	path := lockPath(t)
	pid, stop := startHolder(t, path)

	_, err := fsguard.AcquireLock(path)
	if !errors.Is(err, fsguard.ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
	var le *fsguard.LockedError
	if !errors.As(err, &le) || le.PID != pid || le.Path != path {
		t.Fatalf("LockedError = %+v, want pid %d", le, pid)
	}
	if !strings.Contains(err.Error(), strconv.Itoa(pid)) {
		t.Fatalf("message %q does not name pid %d", err, pid)
	}

	stop() // the holder exits: the kernel drops its lock
	l, err := fsguard.AcquireLock(path)
	if err != nil {
		t.Fatalf("after holder exit: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLockDirectoryAcrossProcesses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, stop := startHolder(t, dir)
	_, err := fsguard.AcquireLock(dir)
	var le *fsguard.LockedError
	if !errors.As(err, &le) || le.PID != 0 {
		t.Fatalf("err = %v, want LockedError without PID", err)
	}
	if !strings.Contains(err.Error(), "PID unknown") {
		t.Fatalf("message = %q", err)
	}
	stop()
	l, err := fsguard.AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
}

func TestLockInProcess(t *testing.T) {
	t.Parallel()
	path := lockPath(t)
	l, err := fsguard.AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if l.Path() != path {
		t.Fatalf("Path = %q", l.Path())
	}
	b, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("lock file = %q, %v", b, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
	if _, err := fsguard.AcquireLock(path); !errors.Is(err, fsguard.ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	var nilLock *fsguard.Lock
	if err := nilLock.Close(); err != nil {
		t.Fatal(err)
	}
	l2, err := fsguard.AcquireLock(path)
	if err != nil {
		t.Fatalf("reacquire: %v", err)
	}
	_ = l2.Close()
}

func TestLockErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path func(t *testing.T) string
	}{
		{"missing parent", func(t *testing.T) string {
			t.Helper()
			return lockPath(t) + "/no/such/LOCK"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := fsguard.AcquireLock(tt.path(t))
			if err == nil || errors.Is(err, fsguard.ErrLocked) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestLockedErrorMessage(t *testing.T) {
	t.Parallel()
	e := &fsguard.LockedError{Path: "p", PID: 7}
	if !errors.Is(e, fsguard.ErrLocked) || !strings.Contains(e.Error(), "process 7") {
		t.Fatalf("%v", e)
	}
}
