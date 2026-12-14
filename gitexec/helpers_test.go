package gitexec_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

// newGit returns a Git with an identity, or skips the test when git is missing.
func newGit(t *testing.T, opts ...gitexec.Option) *gitexec.Git {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	g, err := gitexec.New("", append([]gitexec.Option{gitexec.WithIdentity("Test", "test@example.com")}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = g.Close() })
	return g
}

// must runs git and fails the test on error.
func must(t *testing.T, g *gitexec.Git, dir string, args ...string) string {
	t.Helper()
	out, err := g.Run(t.Context(), dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// newRepo creates a repository with one commit.
func newRepo(t *testing.T, g *gitexec.Git) string {
	t.Helper()
	dir := t.TempDir()
	must(t, g, dir, "init", "--quiet")
	commitFile(t, g, dir, "a.txt", "one\n", "first")
	return dir
}

// commitFile writes a file and commits it.
func commitFile(t *testing.T, g *gitexec.Git, dir, name, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, g, dir, "add", name)
	must(t, g, dir, "commit", "--quiet", "-m", msg)
}
