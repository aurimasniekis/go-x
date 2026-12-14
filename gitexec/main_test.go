package gitexec_test

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Fake git programs, written once before any test runs so no test forks
// while a script is still open for writing.
var fakeDir string

const (
	// fakeTerm ignores SIGTERM (it only records it) and never exits by itself.
	fakeTerm = `#!/bin/sh
trap 'echo got > "$MARK"' TERM
echo ready > "$READY"
while :; do sleep 5 & wait; done
`
	// fakeKid exits on SIGTERM but leaves a child that ignores it and holds
	// the write end of a FIFO, so the test sees EOF when the child is gone.
	fakeKid = `#!/bin/sh
(trap '' TERM; while :; do sleep 5; done) 3>"$ALIVE" &
while :; do sleep 5 & wait; done
`
	// fakeErr fails with credentials in its error message.
	fakeErr = `#!/bin/sh
echo "fatal: unable to access 'https://bob:` + `hunter2@example.com/repo.git?token=abc123': secret-value-77 refused" >&2
exit 3
`
)

func TestMain(m *testing.M) {
	flag.Parse()
	if _, err := exec.LookPath("git"); err != nil {
		fmt.Fprintln(os.Stderr, "git is not installed: skipping the Example functions; tests that need git skip themselves")
		_ = flag.Set("test.skip", "^Example")
	}
	dir, err := os.MkdirTemp("", "gitexec-fake-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeDir = dir
	for name, body := range map[string]string{"fake-term": fakeTerm, "fake-err": fakeErr, "fake-kid": fakeKid} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { //nolint:gosec // test script
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
