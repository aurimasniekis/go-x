package gitexec_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

func refusalCode(err error) gitexec.RefusalCode {
	if r, ok := errors.AsType[*gitexec.RefusalError](err); ok {
		return r.Code
	}
	return ""
}

func TestWorktreeAdd(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	repo := newRepo(t, g)
	wt := filepath.Join(t.TempDir(), "nested", "wt1")
	if err := g.WorktreeAdd(t.Context(), repo, wt, "feat/one", ""); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	if got := must(t, g, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "feat/one\n" {
		t.Errorf("branch = %q", got)
	}
	// Reusing the worktree is a no-op.
	if err := g.WorktreeAdd(t.Context(), repo, wt, "feat/one", ""); err != nil {
		t.Errorf("second WorktreeAdd: %v", err)
	}
	// An existing branch is checked out as it is.
	must(t, g, repo, "branch", "existing")
	wt2 := filepath.Join(t.TempDir(), "wt2")
	if err := g.WorktreeAdd(t.Context(), repo, wt2, "existing", ""); err != nil {
		t.Errorf("existing branch: %v", err)
	}
	// A plain folder is never overwritten.
	plain := t.TempDir()
	if err := g.WorktreeAdd(t.Context(), repo, plain, "other", ""); !errors.Is(err, gitexec.ErrExists) {
		t.Errorf("existing folder = %v, want ErrExists", err)
	}
	for name, tt := range map[string]struct{ path, branch, base string }{
		"relative path": {"rel/wt", "ok", ""},
		"bad branch":    {filepath.Join(t.TempDir(), "x"), "-b", ""},
		"bad base":      {filepath.Join(t.TempDir(), "y"), "ok", "--orphan"},
	} {
		if err := g.WorktreeAdd(t.Context(), repo, tt.path, tt.branch, tt.base); !errors.Is(err, gitexec.ErrInvalidArgument) {
			t.Errorf("%s: error = %v, want ErrInvalidArgument", name, err)
		}
	}
}

func TestWorktreeRemove(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	repo := newRepo(t, g)
	base := t.TempDir()
	newWT := func(t *testing.T, name string) string {
		t.Helper()
		p := filepath.Join(base, name)
		if err := g.WorktreeAdd(t.Context(), repo, p, "b-"+name, ""); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write := func(t *testing.T, p, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name  string
		setup func(t *testing.T) string
		want  gitexec.RefusalCode // "" = removed
	}{
		{"clean", func(t *testing.T) string { t.Helper(); return newWT(t, "clean") }, ""},
		{"modified file", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "modified")
			write(t, p, "a.txt", "changed\n")
			return p
		}, gitexec.RefuseDirty},
		{"staged file", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "staged")
			write(t, p, "new.txt", "x\n")
			must(t, g, p, "add", "new.txt")
			return p
		}, gitexec.RefuseDirty},
		{"untracked file", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "untracked")
			write(t, p, "scratch.txt", "x\n")
			return p
		}, gitexec.RefuseUntracked},
		{"untracked gitignore hiding files", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "ignorefile")
			write(t, p, ".gitignore", "*\n")
			return p
		}, gitexec.RefuseUntracked},
		{"info/exclude cannot hide files", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "exclude")
			gitDir := filepath.Join(repo, ".git", "info")
			if err := os.MkdirAll(gitDir, 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, gitDir, "exclude", "*\n")
			write(t, p, "hidden.txt", "x\n")
			return p
		}, gitexec.RefuseUntracked},
		{"hidden by assume-unchanged", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "assume")
			must(t, g, p, "update-index", "--assume-unchanged", "a.txt")
			write(t, p, "a.txt", "changed\n")
			return p
		}, gitexec.RefuseDirty},
		{"nested repository", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "nested")
			must(t, g, p, "init", "--quiet", "inner")
			return p
		}, gitexec.RefuseUntracked},
		{"locked", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "locked")
			must(t, g, repo, "worktree", "lock", p)
			return p
		}, gitexec.RefuseLocked},
		{"main folder", func(*testing.T) string { return repo }, gitexec.RefuseNotWorktree},
		{"unknown folder", func(t *testing.T) string { t.Helper(); return t.TempDir() }, gitexec.RefuseNotWorktree},
		{"missing path", func(*testing.T) string { return filepath.Join(base, "does-not-exist") }, gitexec.RefuseNotWorktree},
		{"relative path", func(*testing.T) string { return "rel" }, gitexec.RefuseInvalid},
		{"symlink to a worktree", func(t *testing.T) string {
			t.Helper()
			p := newWT(t, "target")
			l := filepath.Join(base, "link")
			if err := os.Symlink(p, l); err != nil {
				t.Fatal(err)
			}
			return l
		}, gitexec.RefuseOutside},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := tt.setup(t)
			t.Parallel()
			_, statErr := os.Lstat(p)
			existed := statErr == nil
			err := g.WorktreeRemove(t.Context(), repo, p)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("WorktreeRemove = %v, want removal", err)
				}
				if _, err := os.Stat(p); err == nil {
					t.Error("the folder is still there")
				}
				return
			}
			if got := refusalCode(err); got != tt.want {
				t.Fatalf("WorktreeRemove = %v (code %q), want refusal %q", err, got, tt.want)
			}
			if _, err := os.Lstat(p); existed && err != nil {
				t.Errorf("a refused removal touched the folder: %v", err)
			}
		})
	}
}

func TestWorktreeRemoveReachable(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	repo := newRepo(t, g)
	tip, _ := g.RevParse(t.Context(), repo, "HEAD")
	base := t.TempDir()
	add := func(name string) string {
		p := filepath.Join(base, name)
		if err := g.WorktreeAdd(t.Context(), repo, p, name, ""); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ahead := add("ahead")
	commitFile(t, g, ahead, "extra.txt", "x\n", "extra")
	even := add("even")

	tests := []struct {
		name string
		path string
		tips []string
		want gitexec.RefusalCode
	}{
		{"commits the remote lacks", ahead, []string{tip}, gitexec.RefuseUnpushed},
		{"no tips", even, nil, gitexec.RefuseUnpushed},
		{"bad tip", even, []string{"main"}, gitexec.RefuseInvalid},
		{"contained", even, []string{tip}, ""},
	}
	for _, tt := range tests {
		err := g.WorktreeRemove(t.Context(), repo, tt.path, gitexec.RequireReachableFrom(tt.tips...))
		if got := refusalCode(err); got != tt.want || (tt.want == "" && err != nil) {
			t.Errorf("%s: error = %v, want code %q", tt.name, err, tt.want)
		}
	}
	// Without the option the commits-ahead worktree is clean and goes.
	if err := g.WorktreeRemove(t.Context(), repo, ahead); err != nil {
		t.Errorf("without RequireReachableFrom: %v", err)
	}
}
