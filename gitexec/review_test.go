package gitexec_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/gitexec"
)

// tar.<format>.command in the repository's configuration runs a program for
// "git archive"; the guard refuses it before git starts.
func TestArchiveTarCommandNeverRuns(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	marker := filepath.Join(t.TempDir(), "tar-ran")
	must(t, g, dir, "config", "tar.tgz.command", "touch '"+marker+"'; cat")
	_, err := g.Run(t.Context(), dir, "archive", "--format=tgz", "-o", filepath.Join(t.TempDir(), "x.tgz"), "HEAD")
	if !errors.Is(err, gitexec.ErrUnsafeConfig) {
		t.Fatalf("archive = %v, want ErrUnsafeConfig", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the tar command ran")
	}
}

// Git's own lookup of ssh treats an empty PATH entry as the current directory,
// which is the untrusted repository.
func TestRelativePathEntryIsDropped(t *testing.T) {
	g := newGit(t)
	dir := newRepo(t, g)
	marker := filepath.Join(t.TempDir(), "ssh-ran")
	script := "#!/bin/sh\ntouch '" + marker + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	t.Setenv("PATH", ":.:rel/bin:"+os.Getenv("PATH"))
	_, _ = g.Run(t.Context(), dir, "ls-remote", "ssh://example.invalid/x")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program from the repository ran through PATH")
	}
}

// Stopping git stops its children too, also those that ignore SIGTERM.
func TestKillReachesChildren(t *testing.T) {
	t.Parallel()
	alive := filepath.Join(t.TempDir(), "alive")
	if err := syscall.Mkfifo(alive, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	g, err := gitexec.New(filepath.Join(fakeDir, "fake-kid"), gitexec.WithKillDelay(50*time.Millisecond), gitexec.WithEnv("ALIVE="+alive))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opened := make(chan *os.File, 1)
	go func() {
		f, err := os.Open(alive) // blocks until the child holds the write end
		if err != nil {
			f = nil
		}
		opened <- f
		cancel()
	}()
	_, err = g.Run(ctx, t.TempDir(), "version")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	f := <-opened
	if f == nil {
		t.Fatal("could not open the FIFO")
	}
	defer func() { _ = f.Close() }()
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, f) // EOF once every holder of the write end is dead
		close(gone)
	}()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("a child of git outlived the call")
	}
}

func TestUnbundleRefspecIsPlain(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	src := newRepo(t, g)
	b, err := g.Bundle(t.Context(), src, "", "HEAD", 0)
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	must(t, g, dst, "init", "--quiet", "--bare")
	tests := []struct{ name, ref, target string }{
		{"glob", "refs/heads/*", "refs/heads/*"},
		{"colon in ref", "HEAD:x", "refs/heads/x"},
		{"colon in target", "HEAD", "refs/heads/x:refs/heads/y"},
		{"caret", "HEAD^", "refs/heads/x"},
		{"tilde", "HEAD~1", "refs/heads/x"},
		{"range", "a..b", "refs/heads/x"},
		{"reflog", "HEAD@{1}", "refs/heads/x"},
		{"target not a full ref", "HEAD", "main"},
		{"target HEAD", "HEAD", "HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := g.Unbundle(t.Context(), dst, b, tt.ref, tt.target); !errors.Is(err, gitexec.ErrInvalidArgument) {
				t.Fatalf("Unbundle = %v, want ErrInvalidArgument", err)
			}
		})
	}
	if out := must(t, g, dst, "for-each-ref"); out != "" {
		t.Errorf("refs were written: %s", out)
	}
}

func TestWorktreeRemoveUnsafeConfigIsARefusal(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	repo := newRepo(t, g)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := g.WorktreeAdd(t.Context(), repo, wt, "b", ""); err != nil {
		t.Fatal(err)
	}
	must(t, g, repo, "config", "core.sshCommand", "/bin/true")
	err := g.WorktreeRemove(t.Context(), repo, wt)
	if refusalCode(err) != gitexec.RefuseUnsafeConfig || !errors.Is(err, gitexec.ErrUnsafeConfig) {
		t.Fatalf("WorktreeRemove = %v, want a RefuseUnsafeConfig refusal wrapping ErrUnsafeConfig", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("the worktree is gone: %v", err)
	}
}

func TestCloseIsConcurrentAndFinal(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _ = g.Close() })
	}
	wg.Wait()
	if _, err := g.Run(t.Context(), dir, "version"); !errors.Is(err, gitexec.ErrClosed) {
		t.Fatalf("Run after Close = %v, want ErrClosed", err)
	}
}

// An include that names a FIFO blocks "git config"; the guard timeout bounds it.
func TestConfigIsBounded(t *testing.T) {
	t.Parallel()
	g := newGit(t, gitexec.WithGuardTimeout(200*time.Millisecond))
	dir := newRepo(t, g)
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	must(t, g, dir, "config", "include.path", fifo)
	_, err := g.Run(t.Context(), dir, "config", "--list")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("config --list = %v, want a deadline error", err)
	}
}
