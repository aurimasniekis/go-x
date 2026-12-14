package gitexec_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

func TestEndedContext(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name string
		call func() error
	}{
		{"run init", func() error { _, err := g.Run(ctx, t.TempDir(), "init"); return err }},
		{"run status", func() error { _, err := g.Run(ctx, dir, "status"); return err }},
		{"check config", func() error { return g.CheckConfig(ctx, dir) }},
		{"worktree remove", func() error { return g.WorktreeRemove(ctx, dir, filepath.Join(dir, "none")) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.call(); err == nil {
				t.Fatal("no error for a canceled context")
			}
		})
	}
	if _, err := g.Run(ctx, dir, "status"); !errors.Is(err, context.Canceled) {
		t.Errorf("status = %v, want context.Canceled", err)
	}
}

// TestGitlinkFilterNotRun plants a clean filter in an embedded repository and
// checks that add -A is refused instead of running it.
func TestGitlinkFilterNotRun(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	setup := newGit(t, gitexec.WithAllowGitlinks())
	dir := newRepo(t, g)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	must(t, g, sub, "init", "--quiet")
	commitFile(t, g, sub, "f.txt", "x\n", "sub")
	// The first add records the embedded repository as a gitlink.
	must(t, setup, dir, "add", "-A")
	must(t, setup, dir, "commit", "--quiet", "-m", "gitlink")

	marker := filepath.Join(t.TempDir(), "marker")
	must(t, setup, sub, "config", "filter.x.clean", "touch "+marker+"; cat")
	if err := os.WriteFile(filepath.Join(sub, ".gitattributes"), []byte("*.txt filter=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "f.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"add", "."}, {"add", "sub"}} {
		if _, err := g.Run(t.Context(), dir, args...); !errors.Is(err, gitexec.ErrGitlink) {
			t.Errorf("git %v = %v, want ErrGitlink", args, err)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the nested repository's filter ran")
	}
}
