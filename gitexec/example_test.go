package gitexec_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/gitexec"
)

// exampleRepo returns a Git with an identity and a repository with one commit.
func exampleRepo() (g *gitexec.Git, dir string, cleanup func(), err error) {
	g, err = gitexec.New("", gitexec.WithIdentity("Example", "example@example.com"))
	if err != nil {
		return nil, "", nil, err
	}
	dir, err = os.MkdirTemp("", "gitexec-example-")
	if err != nil {
		return nil, "", nil, err
	}
	cleanup = func() {
		_ = g.Close()
		_ = os.RemoveAll(dir)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("hello\n"), 0o600); err != nil {
		cleanup()
		return nil, "", nil, err
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "README"}, {"commit", "--quiet", "-m", "first"}} {
		if _, err := g.Run(context.Background(), dir, args...); err != nil {
			cleanup()
			return nil, "", nil, err
		}
	}
	return g, dir, cleanup, nil
}

// New builds a Git; Run runs a subcommand in a directory with a scrubbed
// environment, hooks off and the repository's configuration checked first.
func Example() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	ctx := context.Background()

	out, err := g.Run(ctx, dir, "log", "--format=%s")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))

	// A failing git is an *Error with its exit code and redacted stderr.
	_, err = g.Run(ctx, dir, "show", "no-such-revision")
	var ge *gitexec.Error
	fmt.Println(errors.As(err, &ge), ge.Op, ge.ExitCode)
	// Output:
	// first
	// true show 128
}

// A repository that an agent can write may name programs in its own
// configuration. Run refuses to start git then.
func ExampleGit_CheckConfig() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	ctx := context.Background()

	fmt.Println(g.CheckConfig(ctx, dir))
	if _, err := g.Run(ctx, dir, "config", "core.sshCommand", "/tmp/evil"); err != nil {
		fmt.Println(err)
		return
	}
	err = g.CheckConfig(ctx, dir)
	var ue *gitexec.UnsafeConfigError
	fmt.Println(errors.Is(err, gitexec.ErrUnsafeConfig), errors.As(err, &ue), ue.Key)
	_, err = g.Run(ctx, dir, "status")
	fmt.Println(errors.Is(err, gitexec.ErrUnsafeConfig))
	// Output:
	// <nil>
	// true true core.sshcommand
	// true
}

// Hooks never run, even when the repository has them.
func ExampleGit_Run_hooks() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	ctx := context.Background()

	marker := filepath.Join(dir, "hook-ran")
	hook := "#!/bin/sh\ntouch '" + marker + "'\n"
	if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", "pre-commit"), []byte(hook), 0o700); err != nil { //nolint:gosec // example hook
		fmt.Println(err)
		return
	}
	if _, err := g.Run(ctx, dir, "commit", "--quiet", "--allow-empty", "-m", "second"); err != nil {
		fmt.Println(err)
		return
	}
	_, err = os.Stat(marker)
	fmt.Println("hook ran:", err == nil)
	// Output: hook ran: false
}

// RevParse, IsAncestor and Count answer the usual questions about history.
func ExampleGit_Count() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	ctx := context.Background()

	first, err := g.RevParse(ctx, dir, "HEAD")
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := g.Run(ctx, dir, "commit", "--quiet", "--allow-empty", "-m", "second"); err != nil {
		fmt.Println(err)
		return
	}
	n, _ := g.Count(ctx, dir, first, "HEAD")
	anc, _ := g.IsAncestor(ctx, dir, first, "HEAD")
	_, missing := g.RevParse(ctx, dir, "nope")
	fmt.Println(n, anc, errors.Is(missing, gitexec.ErrRefNotFound))
	// Output: 1 true true
}

// A bundle carries commits between repositories without a network.
func ExampleGit_Bundle() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	ctx := context.Background()

	bundle, err := g.Bundle(ctx, dir, "", "HEAD", 1<<20)
	if err != nil {
		fmt.Println(err)
		return
	}
	other, err := os.MkdirTemp("", "gitexec-example-")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(other) }()
	if _, err := g.Run(ctx, other, "init", "--quiet"); err != nil {
		fmt.Println(err)
		return
	}
	commit, err := g.Unbundle(ctx, other, bundle, "HEAD", "refs/heads/imported")
	if err != nil {
		fmt.Println(err)
		return
	}
	want, _ := g.RevParse(ctx, dir, "HEAD")
	fmt.Println(commit == want)
	// Output: true
}

// WorktreeAdd gives a branch its own folder; WorktreeRemove removes it only
// when nothing would be lost.
func ExampleGit_WorktreeRemove() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()
	ctx := context.Background()

	wt := filepath.Join(dir, "..", filepath.Base(dir)+"-wt")
	if err := g.WorktreeAdd(ctx, dir, wt, "feature", ""); err != nil {
		fmt.Println(err)
		return
	}
	if err := os.WriteFile(filepath.Join(wt, "scratch.txt"), []byte("unsaved\n"), 0o600); err != nil {
		fmt.Println(err)
		return
	}
	err = g.WorktreeRemove(ctx, dir, wt)
	var refusal *gitexec.RefusalError
	fmt.Println(errors.As(err, &refusal), refusal.Code)

	_ = os.Remove(filepath.Join(wt, "scratch.txt"))
	fmt.Println(g.WorktreeRemove(ctx, dir, wt))
	// Output:
	// true untracked
	// <nil>
}

// ClearStaleIndexLock removes the index.lock a killed git left behind.
func ExampleGit_ClearStaleIndexLock() {
	g, dir, cleanup, err := exampleRepo()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cleanup()

	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		fmt.Println(err)
		return
	}
	removed, err := g.ClearStaleIndexLock(dir, 1) // any lock at least 1ns old
	fmt.Println(removed, err)
	// Output: true <nil>
}

// ParseRemote checks a clone address before it is given to git: no
// credentials, no remote helpers, no option injection.
func ExampleParseRemote() {
	r, err := gitexec.ParseRemote("git@github.com:aurimasniekis/go-x.git")
	fmt.Println(r.Scheme, r.User, r.Host, r.Path, r.SSH(), err)

	_, err = gitexec.ParseRemote("ext::sh -c 'touch /tmp/pwned'")
	fmt.Println(errors.Is(err, gitexec.ErrInvalidRemote))

	_, err = gitexec.ParseRemote("https://user:secret@example.com/repo.git")
	fmt.Println(err)
	// Output:
	// scp git github.com aurimasniekis/go-x.git true <nil>
	// true
	// gitexec: invalid remote: address has credentials
}

// RedactURL is for logs and error messages.
func ExampleRedactURL() {
	fmt.Println(gitexec.RedactURL("https://user:secret@example.com/repo.git?token=abc"))
	fmt.Println(gitexec.RedactURL("ssh://git@example.com/repo.git"))
	// Output:
	// https://example.com/repo.git
	// ssh://git@example.com/repo.git
}

// ValidBranch and ValidRelPath check names before they reach a command line.
func ExampleValidBranch() {
	for _, s := range []string{"feat/login", "-rf", "a..b", "release.lock"} {
		fmt.Println(s, gitexec.ValidBranch(s))
	}
	fmt.Println(gitexec.ValidRelPath("docs/guide.md"), gitexec.ValidRelPath("../etc"))
	// Output:
	// feat/login true
	// -rf false
	// a..b false
	// release.lock false
	// true false
}
