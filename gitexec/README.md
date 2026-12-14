# gitexec

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/gitexec.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/gitexec)

Run the git CLI safely in repositories an untrusted agent can write to:
scrubbed environment, no hooks, guarded repository configuration, graceful
kill, bundles and worktrees. Standard library only, plus `redact` for
optional stderr redaction.

## Install

```sh
go get github.com/aurimasniekis/go-x/gitexec@latest
```

## Usage

```go
g, err := gitexec.New("", gitexec.WithIdentity("Agent", "agent@example.com"))
if err != nil {
    return err
}
defer g.Close()

out, err := g.Run(ctx, repoDir, "log", "--format=%s", "-n", "5")
var ge *gitexec.Error
if errors.As(err, &ge) {
    log.Printf("git %s exited %d: %s", ge.Op, ge.ExitCode, ge.Stderr)
}
if errors.Is(err, gitexec.ErrUnsafeConfig) {
    // the repository's .git/config names a program; git was not started
}
```

What every call does:

- builds the environment from scratch (no inherited `GIT_*`, no global or
  system config, no prompts, a private empty `HOME`);
- forces `core.hooksPath=/dev/null`, `core.fsmonitor=false`, no submodule
  recursion and no `ext::` transport;
- refuses repositories whose configuration would run a program;
- stops a git that outlives its context, and its children (one process
  group), with SIGTERM, then SIGKILL after the kill delay;
- drops empty and relative `PATH` entries, so git never runs a program from
  the repository.

The configuration guard is a denylist of known keys and therefore defence in
depth; the forced options and the environment carry the protection.

## Guides

- [Running git safely](docs/running.md): what is guarded, how, and what is not.
- [Worktrees, bundles and locks](docs/worktrees.md): add and remove worktrees without losing work, move commits offline, clear stale locks.
- [Repository addresses and names](docs/remotes.md): validate clone URLs, branches and paths; redact credentials.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
