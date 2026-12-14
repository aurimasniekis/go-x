package gitexec

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrGitlink is returned by [Git.Gitlinks] (and by [Git.Run] with
// unless [WithAllowGitlinks]) for an index that records a submodule or an embedded
// repository; the message names the path.
var ErrGitlink = errors.New("gitexec: the index has a submodule or an embedded git repository")

// ErrUnsafeConfig matches (with [errors.Is]) the error returned when a
// repository's configuration would make git run a program or reach a
// transport the caller did not choose. The error itself is an
// [*UnsafeConfigError].
var ErrUnsafeConfig = errors.New("gitexec: unsafe repository configuration")

// UnsafeConfigError names the configuration key that was refused.
type UnsafeConfigError struct {
	// Key is the lower-cased configuration key, for example "core.sshcommand".
	Key string
}

// Error describes the refused key and how to fix it.
func (e *UnsafeConfigError) Error() string {
	return "gitexec: the repository's git configuration sets " + e.Key + ", which would run a program; remove it from the repository's configuration"
}

// Is makes errors.Is(err, ErrUnsafeConfig) true.
func (e *UnsafeConfigError) Is(target error) bool { return target == ErrUnsafeConfig }

// unsafeConfig matches repository configuration that makes git run a program
// or reach a transport the caller did not choose: filter, merge and diff
// drivers, pagers, editors, SSH and proxy commands, credential helpers,
// includes, URL rewriting, protocol allowances, hooks and fsmonitor.
var unsafeConfig = regexp.MustCompile(`^(filter\..+\.(clean|smudge|process)|merge\..+\.driver|diff\..+\.(command|textconv)|diff\.external|` +
	`core\.(sshcommand|gitproxy|askpass|pager|editor|alternaterefscommand|worktree|hookspath)|sequence\.editor|include\.path|includeif\..+\.path|` +
	`credential\..*|http\..*|remote\..+\.proxy|uploadpack\.packobjectshook|gc\..*hook|remote\..+\.(uploadpack|receivepack|vcs)|gpg\..*program|protocol\..*allow|` +
	`url\..+\.(insteadof|pushinsteadof)|ssh\.variant|` +
	`hook\..+|trailer\..+\.(cmd|command)|interactive\.difffilter|(difftool|mergetool)\..+\.(cmd|path)|` +
	`(browser|man)\..+\.(cmd|path)|web\.browser|gpg\.ssh\.defaultkeycommand|` +
	`tar\..+\.command|imap\.tunnel|sendemail\..*(cmd|smtpserver)|guitool\..+\.cmd|instaweb\.httpd)$`)

// Keys that are unsafe by value only.
var (
	reSubmoduleUpdate = regexp.MustCompile(`^submodule\..+\.update$`)
	reAlias           = regexp.MustCompile(`^alias\..+$`)
	rePagerKey        = regexp.MustCompile(`^pager\..+$`)
	// reBool is what git reads as a boolean: true/yes/on, false/no/off, "" or
	// an integer.
	reBool = regexp.MustCompile(`^(true|false|yes|no|on|off|[+-]?[0-9]+[kmg]?)?$`)
	// reOff is the explicit "off" values of core.fsmonitor.
	reOff = regexp.MustCompile(`^(false|no|off|0)$`)
)

// configListArgs is the git command whose output [checkConfigList] checks.
func configListArgs() []string { return []string{"config", "--list", "--show-scope", "-z"} }

// CheckConfig refuses a repository whose own configuration (the local and
// worktree scopes, with everything they include) would make git run a
// program: filter, merge and diff drivers, pagers, editors, SSH and proxy
// commands, credential helpers, HTTP transport settings (proxy, TLS, cookies), includes, URL rewriting, protocol
// allowances, hooks, fsmonitor and core.worktree, and the values of
// submodule.<name>.update and alias.<name> that start with "!" or of
// pager.<cmd> that name a program. The command-line options of this package
// and the node's global and system configuration (which a Git ignores) are
// not judged.
//
// It returns an [*UnsafeConfigError] (matching [ErrUnsafeConfig]) naming the
// key, or an [*Error] when git itself fails. A directory that is not a
// repository has no repository configuration and passes.
//
// CheckConfig is defense in depth: it is a list of known keys, not a proof.
// The protection that does not depend on knowing every key is the set of -c
// options forced on every call and the scrubbed environment. [Git.Run]
// calls CheckConfig itself before every subcommand but init, clone, config
// and version.
func (g *Git) CheckConfig(ctx context.Context, dir string) error {
	if err := checkArgs(dir, []string{"config"}); err != nil {
		return err
	}
	gctx, cancel := context.WithTimeout(ctx, g.guardTimeout)
	defer cancel()
	return g.checkConfig(gctx, dir)
}

func (g *Git) checkConfig(ctx context.Context, dir string) error {
	list, err := g.exec(ctx, dir, execOpts{}, configListArgs()...)
	if err != nil {
		return err
	}
	return checkConfigList(string(list))
}

// checkConfigList checks the output of "git config --list --show-scope -z":
// NUL-terminated fields, alternating the scope and an entry (a name, and a
// newline and the value unless the key has none). Only local and worktree
// entries are judged.
func checkConfigList(list string) error {
	fields := strings.Split(list, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] != "local" && fields[i] != "worktree" {
			continue
		}
		name, value, hasValue := strings.Cut(fields[i+1], "\n")
		name = strings.ToLower(strings.TrimSpace(name))
		// git does not trim a quoted value, so pager.<cmd> = "true " names a
		// program: judge it untrimmed. The other value checks trim, which
		// errs safe.
		raw := strings.ToLower(value)
		value = strings.TrimSpace(raw)
		switch {
		case name == "":
			continue
		case unsafeConfig.MatchString(name),
			name == "core.fsmonitor" && (!hasValue || !reOff.MatchString(value)),
			(reSubmoduleUpdate.MatchString(name) || reAlias.MatchString(name)) && strings.HasPrefix(value, "!"),
			rePagerKey.MatchString(name) && !reBool.MatchString(raw):
			return &UnsafeConfigError{Key: name}
		}
	}
	return nil
}

// Gitlinks refuses a repository whose index records a gitlink (a submodule
// or an embedded repository). For a gitlink whose folder holds a .git, git
// runs a child git in that folder, with that repository's own configuration
// and in whatever git directory its .git names. The error says which path
// and is not an [ErrUnsafeConfig]; git failures are an [*Error].
func (g *Git) Gitlinks(ctx context.Context, dir string) error {
	if err := checkArgs(dir, []string{"ls-files"}); err != nil {
		return err
	}
	gctx, cancel := context.WithTimeout(ctx, g.guardTimeout)
	defer cancel()
	if err := g.checkConfig(gctx, dir); err != nil {
		return err
	}
	return g.gitlinks(gctx, dir)
}

func (g *Git) gitlinks(ctx context.Context, dir string) error {
	out, err := g.exec(ctx, dir, execOpts{}, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	for e := range strings.SplitSeq(string(out), "\x00") {
		if strings.HasPrefix(e, "160000 ") {
			_, path, _ := strings.Cut(e, "\t")
			return fmt.Errorf("%w: %s (remove it from the index with git rm --cached)", ErrGitlink, path)
		}
	}
	return nil
}
