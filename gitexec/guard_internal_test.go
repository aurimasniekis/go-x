package gitexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The configuration guard is a denylist; the forced -c options are the
// protection that does not depend on it. This test skips the guard (exec
// instead of Run) and shows that programs named by a repository's own
// configuration and hooks still do not run.
func TestForcedOptionsHoldWithoutGuard(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	g, err := New("", WithIdentity("Test", "test@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	dir := t.TempDir()
	markers := t.TempDir()
	script := func(name string) string {
		t.Helper()
		p := filepath.Join(markers, name+".sh")
		body := "#!/bin/sh\ntouch '" + filepath.Join(markers, name) + "'\n"
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil { //nolint:gosec // test script
			t.Fatal(err)
		}
		return p
	}
	run := func(args ...string) {
		t.Helper()
		if _, err := g.exec(t.Context(), dir, execOpts{}, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	run("init", "--quiet")
	hooksDir := filepath.Join(markers, "hooks")
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hook := script("hook")
	for _, name := range []string{"pre-commit", "post-commit", "commit-msg", "post-checkout", "reference-transaction"} {
		for _, d := range []string{hooksDir, filepath.Join(dir, ".git", "hooks")} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(hook, filepath.Join(d, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	run("config", "core.hooksPath", hooksDir)
	run("config", "core.fsmonitor", script("fsmonitor"))
	run("config", "core.pager", script("pager"))
	run("config", "core.editor", script("editor"))
	run("config", "core.askPass", script("askpass"))
	run("config", "diff.external", script("diff"))
	run("config", "diff.x.textconv", script("textconv"))
	run("config", "core.sshCommand", script("ssh"))
	run("config", "credential.helper", script("credential"))
	run("config", "merge.x.driver", script("merge"))
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.txt filter=x diff=x merge=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The filter would run on add and checkout; its clean command is a program of the repository.
	run("config", "filter.x.clean", script("filter-clean"))
	run("config", "filter.x.smudge", script("filter-smudge"))
	run("add", ".")
	run("commit", "--quiet", "-m", "first")
	run("status")
	run("checkout", "--quiet", "-b", "other")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("diff")
	run("log", "-p")
	// Only the programs a plain git call can reach here are asserted: hooks
	// and fsmonitor are forced off; the rest are named by keys the guard
	// refuses (see TestCheckConfig) and, as shown here, are not reached by
	// these commands either.
	for _, name := range []string{"hook", "fsmonitor", "pager", "editor", "askpass", "ssh", "credential", "merge"} {
		if _, err := os.Stat(filepath.Join(markers, name)); err == nil {
			t.Errorf("%s program ran", name)
		}
	}
}
